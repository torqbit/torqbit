package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/rules"
)

// ---------------------------------------------------------------------------
// Pure rightsizing math (no API access; unit-tested directly).
// ---------------------------------------------------------------------------

// K8sPricing is the blended hourly price of a vCPU and a GiB of RAM.
type K8sPricing struct {
	VCPUHourUSD float64
	GiBHourUSD  float64
}

// RightsizeParams tunes recommendations.
type RightsizeParams struct {
	Pricing K8sPricing
	// HeadroomPercent is added to observed peak usage (25 = +25%).
	HeadroomPercent float64
	MinCPUMilli     int64
	MinMemoryMiB    int64
	// MinReductionPercent ignores changes smaller than this in both dimensions.
	MinReductionPercent float64
}

// Granularity of recommended values, to keep manifests readable.
const (
	cpuStepMilli = 5
	memStepMiB   = 4
)

// RecommendRequests returns new requests: peak usage plus headroom, rounded
// up, floored at the minimums and never above the current request (Torqbit
// only downsizes). A zero current request is left as-is.
func RecommendRequests(current, peakUsage Resources, p RightsizeParams) Resources {
	factor := 1 + p.HeadroomPercent/100
	rec := Resources{
		CPUMilli:  roundUp(int64(math.Ceil(float64(peakUsage.CPUMilli)*factor)), cpuStepMilli),
		MemoryMiB: roundUp(int64(math.Ceil(float64(peakUsage.MemoryMiB)*factor)), memStepMiB),
	}
	rec.CPUMilli = max(rec.CPUMilli, p.MinCPUMilli)
	rec.MemoryMiB = max(rec.MemoryMiB, p.MinMemoryMiB)
	if current.CPUMilli == 0 || rec.CPUMilli > current.CPUMilli {
		rec.CPUMilli = current.CPUMilli
	}
	if current.MemoryMiB == 0 || rec.MemoryMiB > current.MemoryMiB {
		rec.MemoryMiB = current.MemoryMiB
	}
	return rec
}

func roundUp(v, step int64) int64 {
	if v <= 0 {
		return 0
	}
	return ((v + step - 1) / step) * step
}

// MonthlyCost is the monthly USD cost of reserving r on a node.
func MonthlyCost(r Resources, p K8sPricing) float64 {
	return (float64(r.CPUMilli)/1000*p.VCPUHourUSD + float64(r.MemoryMiB)/1024*p.GiBHourUSD) * HoursPerMonth
}

// ContainerSample is one observation of a container's requests and usage.
type ContainerSample struct {
	Cluster   string
	Namespace string
	OwnerKind string // Deployment, StatefulSet, DaemonSet, ReplicaSet, Pod
	OwnerName string
	Pod       string
	Container string
	Requests  Resources
	Usage     Resources
	// HasHPA marks workloads scaled by a HorizontalPodAutoscaler.
	HasHPA bool
}

type workloadKey struct{ ns, kind, name, container string }

// containerResources groups samples into one resource per workload container.
func containerResources(samples []ContainerSample) []*Resource {
	groups := map[workloadKey]*Resource{}
	var out []*Resource
	for _, s := range samples {
		k := workloadKey{s.Namespace, s.OwnerKind, s.OwnerName, s.Container}
		r, ok := groups[k]
		if !ok {
			kind := strings.ToLower(s.OwnerKind)
			r = &Resource{Kind: KindContainer, Provider: ProviderK8s, Account: s.Cluster, Namespace: s.Namespace, Type: s.OwnerKind,
				ID: s.OwnerName + "/" + s.Container, Name: s.OwnerName, shortID: s.OwnerName,
				findingID:   fmt.Sprintf("k8s/%s/%s/%s/%s", s.Namespace, kind, s.OwnerName, s.Container),
				displayName: fmt.Sprintf("%s/%s [%s]", kind, s.OwnerName, s.Container)}
			groups[k] = r
			out = append(out, r)
		}
		r.Containers = append(r.Containers, s)
	}
	return out
}

// evalContainers takes the peak usage of each workload container across
// replicas and samples, and recommends lower requests.
func evalContainers(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	p := RightsizeParams{Pricing: e.k8sPrice, HeadroomPercent: rule.Param("headroom_pct"), MinReductionPercent: rule.Param("min_reduction_pct"),
		MinCPUMilli: int64(rule.Param("min_cpu_millicores")), MinMemoryMiB: int64(rule.Param("min_memory_mib"))}
	var out []WasteFinding
	for _, r := range rs {
		if len(r.Containers) == 0 {
			continue
		}
		s := r.Containers[0]
		var peak, cur Resources
		pods := map[string]struct{}{}
		for _, c := range r.Containers {
			pods[c.Pod] = struct{}{}
			peak.CPUMilli = max(peak.CPUMilli, c.Usage.CPUMilli)
			peak.MemoryMiB = max(peak.MemoryMiB, c.Usage.MemoryMiB)
			cur.CPUMilli = max(cur.CPUMilli, c.Requests.CPUMilli)
			cur.MemoryMiB = max(cur.MemoryMiB, c.Requests.MemoryMiB)
			s.HasHPA = s.HasHPA || c.HasHPA
		}
		replicas := len(pods)
		curCost := MonthlyCost(cur, p.Pricing) * float64(replicas)
		r.MonthlyCostUSD = curCost
		if r.NoData {
			continue
		}
		r.Metrics = map[string]float64{
			"replicas":          float64(replicas),
			"peak_cpu_milli":    float64(peak.CPUMilli),
			"peak_memory_mib":   float64(peak.MemoryMiB),
			"request_cpu_milli": float64(cur.CPUMilli),
			"request_mem_mib":   float64(cur.MemoryMiB),
		}
		if cur.CPUMilli == 0 && cur.MemoryMiB == 0 {
			continue // BestEffort pods reserve nothing
		}
		rec := RecommendRequests(cur, peak, p)
		if reductionPct(cur.CPUMilli, rec.CPUMilli) < p.MinReductionPercent &&
			reductionPct(cur.MemoryMiB, rec.MemoryMiB) < p.MinReductionPercent {
			continue
		}
		saving := curCost - MonthlyCost(rec, p.Pricing)*float64(replicas)
		if saving <= 0 {
			continue
		}
		reason := fmt.Sprintf("Peak usage across %d replica(s) plus %.0f%% headroom is well below requests.", replicas, p.HeadroomPercent)
		if s.HasHPA {
			reason += " An HPA scales this workload: utilization targets are relative to requests, so lowering requests raises reported utilization and may add replicas; adjust the HPA target with this change."
		}
		f := newFinding(r, CategoryPodRightsizing)
		f.Current = fmt.Sprintf("cpu %s, mem %s", FormatCPU(cur.CPUMilli), FormatMem(cur.MemoryMiB))
		f.Recommended = fmt.Sprintf("cpu %s, mem %s", FormatCPU(rec.CPUMilli), FormatMem(rec.MemoryMiB))
		f.Utilization = fmt.Sprintf("cpu %s / mem %s peak", pct(peak.CPUMilli, cur.CPUMilli), pct(peak.MemoryMiB, cur.MemoryMiB))
		f.Reason, f.MonthlyCostUSD, f.MonthlySavingsUSD = reason, curCost, saving
		f.Actions = e.containerFix(rule, s, cur, rec)
		out = append(out, f)
	}
	return out
}

func (e *Engine) containerFix(rule *rules.Rule, s ContainerSample, cur, rec Resources) []DownsizeAction {
	vars := map[string]string{"namespace": s.Namespace, "kind": strings.ToLower(s.OwnerKind), "owner_kind": s.OwnerKind, "name": s.OwnerName,
		"pod": s.Pod, "container": s.Container, "cpu": FormatCPU(rec.CPUMilli), "memory": FormatMem(rec.MemoryMiB)}
	switch s.OwnerKind {
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet":
	default:
		return e.fix(rule, "unmanaged", vars)
	}
	actions := e.fix(rule, "workload", vars)
	for i := range actions {
		actions[i].Kind = ActionK8sPatch
		actions[i].Patch = &K8sPatch{Namespace: s.Namespace, Kind: s.OwnerKind, Name: s.OwnerName, Container: s.Container, Current: cur, Recommended: rec}
	}
	return actions
}

func reductionPct(cur, rec int64) float64 {
	if cur <= 0 {
		return 0
	}
	return float64(cur-rec) / float64(cur) * 100
}

func pct(used, total int64) string {
	if total <= 0 {
		return "n/a"
	}
	return fmt.Sprintf("%.0f%%", float64(used)/float64(total)*100)
}

// FormatCPU renders millicores the way Kubernetes manifests do.
func FormatCPU(milli int64) string {
	if milli%1000 == 0 && milli > 0 {
		return fmt.Sprintf("%d", milli/1000)
	}
	return fmt.Sprintf("%dm", milli)
}

// FormatMem renders MiB as Mi or Gi.
func FormatMem(mib int64) string {
	if mib%1024 == 0 && mib > 0 {
		return fmt.Sprintf("%dGi", mib/1024)
	}
	return fmt.Sprintf("%dMi", mib)
}

// NodeSample summarizes one node.
type NodeSample struct {
	Cluster      string
	Name         string
	InstanceType string
	Zone         string
	Allocatable  Resources
	Requested    Resources
	Usage        Resources
	ControlPlane bool
	// Unschedulable nodes are already cordoned and are skipped.
	Unschedulable bool
}

func nodeResource(n NodeSample) *Resource {
	return &Resource{Kind: KindNode, Provider: ProviderK8s, Account: n.Cluster, Region: n.Zone, Type: "Node", ID: n.Name, Name: n.Name,
		findingID: "k8s/node/" + n.Name, Node: &n}
}

// evalNodes finds nodes whose pods fit on the remaining nodes. It removes
// nodes greedily (emptiest first) while the rest of the cluster stays below
// the target fill of allocatable in both CPU and memory.
func evalNodes(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	lowRequest, lowUsage, targetFill := rule.Param("low_request_pct"), rule.Param("low_usage_pct"), rule.Param("target_fill_pct")/100
	byName := map[string]*Resource{}
	var candidates []NodeSample
	pool := make([]NodeSample, 0, len(rs))
	for _, r := range rs {
		n := *r.Node
		if r.NoData {
			return nil // the capacity of the pool is not known
		}
		byName[n.Name] = r
		if n.ControlPlane || n.Unschedulable || n.Allocatable.CPUMilli == 0 || n.Allocatable.MemoryMiB == 0 {
			continue
		}
		pool = append(pool, n)
		reqCPU := float64(n.Requested.CPUMilli) / float64(n.Allocatable.CPUMilli) * 100
		reqMem := float64(n.Requested.MemoryMiB) / float64(n.Allocatable.MemoryMiB) * 100
		useCPU := float64(n.Usage.CPUMilli) / float64(n.Allocatable.CPUMilli) * 100
		useMem := float64(n.Usage.MemoryMiB) / float64(n.Allocatable.MemoryMiB) * 100
		r.Metrics = map[string]float64{"request_cpu_pct": reqCPU, "request_mem_pct": reqMem, "usage_cpu_pct": useCPU, "usage_mem_pct": useMem}
		if reqCPU < lowRequest && reqMem < lowRequest && useCPU < lowUsage && useMem < lowUsage {
			candidates = append(candidates, n)
		}
	}
	if len(pool) < 2 {
		return nil
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		ai := float64(a.Requested.CPUMilli)/float64(a.Allocatable.CPUMilli) + float64(a.Requested.MemoryMiB)/float64(a.Allocatable.MemoryMiB)
		bi := float64(b.Requested.CPUMilli)/float64(b.Allocatable.CPUMilli) + float64(b.Requested.MemoryMiB)/float64(b.Allocatable.MemoryMiB)
		if ai != bi {
			return ai < bi
		}
		return a.Name < b.Name
	})

	removed := map[string]bool{}
	// extra[name] tracks requests moved onto nodes that remain.
	var movedCPU, movedMem int64
	var out []WasteFinding
	for _, c := range candidates {
		var spareCPU, spareMem int64
		remaining := 0
		for _, n := range pool {
			if n.Name == c.Name || removed[n.Name] {
				continue
			}
			remaining++
			spareCPU += int64(float64(n.Allocatable.CPUMilli)*targetFill) - n.Requested.CPUMilli
			spareMem += int64(float64(n.Allocatable.MemoryMiB)*targetFill) - n.Requested.MemoryMiB
		}
		spareCPU -= movedCPU
		spareMem -= movedMem
		if remaining == 0 || spareCPU < c.Requested.CPUMilli || spareMem < c.Requested.MemoryMiB {
			continue
		}
		removed[c.Name] = true
		movedCPU += c.Requested.CPUMilli
		movedMem += c.Requested.MemoryMiB
		it := c.InstanceType
		if it == "" {
			it = "node"
		}
		r := byName[c.Name]
		f := newFinding(r, CategoryNodeIdle)
		f.Metrics = nil // the utilization text covers them
		f.Current = fmt.Sprintf("%s (%s cpu, %s mem)", it, FormatCPU(c.Allocatable.CPUMilli), FormatMem(c.Allocatable.MemoryMiB))
		f.Recommended = "drain and remove"
		f.Utilization = fmt.Sprintf("requests cpu %s / mem %s, usage cpu %s / mem %s",
			pct(c.Requested.CPUMilli, c.Allocatable.CPUMilli), pct(c.Requested.MemoryMiB, c.Allocatable.MemoryMiB),
			pct(c.Usage.CPUMilli, c.Allocatable.CPUMilli), pct(c.Usage.MemoryMiB, c.Allocatable.MemoryMiB))
		f.Reason = fmt.Sprintf("Its pods fit on the remaining nodes while keeping them under %.0f%% requested. If cluster-autoscaler or Karpenter manages this pool, lower the pool minimum instead of draining by hand.", targetFill*100)
		f.MonthlyCostUSD, f.MonthlySavingsUSD = r.MonthlyCostUSD, r.MonthlyCostUSD
		f.Actions = e.fix(rule, "drain", map[string]string{"name": c.Name})
		out = append(out, f)
	}
	return out
}

// ---------------------------------------------------------------------------
// Live scanner.
// ---------------------------------------------------------------------------

// K8sScanner reads pods, workloads, nodes and metrics.k8s.io. It needs only
// get/list on those resources (see deploy/helm ClusterRole).
type K8sScanner struct {
	cfg config.K8sAuditConfig
	log *slog.Logger

	initOnce  sync.Once
	initErr   error
	client    kubernetes.Interface
	metrics   metricsclient.Interface
	cluster   string
	peaksMu   sync.Mutex
	peaks     map[string]peakEntry
	retention time.Duration
}

type peakEntry struct {
	usage Resources
	cpuAt time.Time
	memAt time.Time
}

// NewK8sScanner builds a collector. Clients are created lazily on first use.
func NewK8sScanner(cfg config.K8sAuditConfig, log *slog.Logger) *K8sScanner {
	if log == nil {
		log = slog.Default()
	}
	return &K8sScanner{cfg: cfg, log: log, peaks: map[string]peakEntry{}, retention: 24 * time.Hour}
}

// Name implements Collector.
func (s *K8sScanner) Name() Provider { return ProviderK8s }

// Detect implements Collector.
func (s *K8sScanner) Detect() (bool, string) {
	if os.Getenv("KUBERNETES_SERVICE_HOST") != "" {
		return true, "in-cluster"
	}
	for _, p := range s.kubeconfigPaths() {
		if _, err := os.Stat(p); err == nil {
			return true, p
		}
	}
	return false, "no in-cluster service account or kubeconfig found"
}

func (s *K8sScanner) kubeconfigPaths() []string {
	if s.cfg.Kubeconfig != "" {
		return []string{s.cfg.Kubeconfig}
	}
	if v := os.Getenv("KUBECONFIG"); v != "" {
		return filepath.SplitList(v)
	}
	if home, err := os.UserHomeDir(); err == nil {
		return []string{filepath.Join(home, ".kube", "config")}
	}
	return nil
}

func (s *K8sScanner) init() error {
	s.initOnce.Do(func() {
		var rc *rest.Config
		var err error
		if os.Getenv("KUBERNETES_SERVICE_HOST") != "" && s.cfg.Kubeconfig == "" {
			rc, err = rest.InClusterConfig()
			s.cluster = envOr("TORQBIT_CLUSTER_NAME", "in-cluster")
		}
		if rc == nil {
			rules := clientcmd.NewDefaultClientConfigLoadingRules()
			if s.cfg.Kubeconfig != "" {
				rules.ExplicitPath = s.cfg.Kubeconfig
			}
			cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(rules, &clientcmd.ConfigOverrides{})
			rc, err = cc.ClientConfig()
			if raw, rerr := cc.RawConfig(); rerr == nil {
				s.cluster = envOr("TORQBIT_CLUSTER_NAME", raw.CurrentContext)
			}
		}
		if err != nil {
			s.initErr = fmt.Errorf("%w: %v", ErrNotConfigured, err)
			return
		}
		rc.UserAgent = "torqbit-auditor (read-only)"
		rc.QPS, rc.Burst = 20, 40
		if s.client, err = kubernetes.NewForConfig(rc); err != nil {
			s.initErr = err
			return
		}
		s.metrics, s.initErr = metricsclient.NewForConfig(rc)
	})
	return s.initErr
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func (s *K8sScanner) namespaceAllowed(ns string) bool {
	if len(s.cfg.Namespaces) > 0 && !slices.Contains(s.cfg.Namespaces, ns) {
		return false
	}
	return !slices.Contains(s.cfg.ExcludeNamespaces, ns)
}

// Discover implements Collector.
func (s *K8sScanner) Discover(ctx context.Context) (*Inventory, error) {
	if err := s.init(); err != nil {
		return nil, err
	}
	pods, err := s.listPods(ctx)
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	rsOwners, err := s.replicaSetOwners(ctx)
	if err != nil {
		return nil, fmt.Errorf("list replicasets: %w", err)
	}
	hpas := s.hpaTargets(ctx)

	var cs []ContainerSample
	podLabels := map[string]map[string]string{}
	podsByNode := map[string][]*corev1.Pod{}
	for i := range pods {
		pod := &pods[i]
		if pod.Status.Phase != corev1.PodRunning && pod.Status.Phase != corev1.PodPending {
			continue
		}
		podsByNode[pod.Spec.NodeName] = append(podsByNode[pod.Spec.NodeName], pod)
		if !s.namespaceAllowed(pod.Namespace) || pod.Status.Phase != corev1.PodRunning {
			continue
		}
		kind, name, ok := resolveOwner(pod, rsOwners)
		if !ok {
			continue
		}
		podLabels[pod.Namespace+"/"+pod.Name] = pod.Labels
		for _, c := range pod.Spec.Containers {
			cs = append(cs, ContainerSample{
				Cluster: s.cluster, Namespace: pod.Namespace, OwnerKind: kind, OwnerName: name,
				Pod: pod.Name, Container: c.Name,
				Requests: requestsOf(c.Resources.Requests),
				HasHPA:   hpas[pod.Namespace+"/"+kind+"/"+name],
			})
		}
	}
	inv := &Inventory{}
	inv.add(Scope{Account: s.cluster, Kind: KindContainer, Namespaces: s.cfg.Namespaces, ExcludeNamespaces: s.cfg.ExcludeNamespaces}, containerResources(cs))
	for _, r := range inv.Resources {
		r.NoData = true
		r.setTags(podLabels[r.Namespace+"/"+r.Containers[0].Pod])
	}
	nodes, err := s.listNodes(ctx, podsByNode)
	if err != nil {
		s.log.Warn("node consolidation analysis skipped", "err", err)
		return inv, nil
	}
	inv.add(Scope{Account: s.cluster, Kind: KindNode}, nodes)
	return inv, nil
}

// Metrics implements Collector.
func (s *K8sScanner) Metrics(ctx context.Context, rs []*Resource) error {
	samples := max(s.cfg.Samples, 1)
	usage := map[string]Resources{} // ns/pod/container -> peak this scan
	for i := 0; i < samples; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.cfg.SampleInterval):
			}
		}
		pm, err := s.metrics.MetricsV1beta1().PodMetricses("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return fmt.Errorf("metrics.k8s.io unavailable (is metrics-server installed?): %w", err)
		}
		mergePodMetrics(usage, pm.Items)
	}
	usage = s.applyRollingPeaks(usage)

	var nodes []*Resource
	for _, r := range rs {
		if r.Kind == KindNode {
			nodes = append(nodes, r)
			continue
		}
		// Pods that just started have no metrics yet; judge the others.
		var measured []ContainerSample
		for _, c := range r.Containers {
			if u, seen := usage[c.Namespace+"/"+c.Pod+"/"+c.Container]; seen {
				c.Usage = u
				measured = append(measured, c)
			}
		}
		if len(measured) > 0 {
			r.Containers, r.NoData = measured, false
		}
	}
	if len(nodes) == 0 {
		return nil
	}
	nm, err := s.metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{})
	if err != nil {
		s.log.Warn("node consolidation analysis skipped", "err", err)
		return nil
	}
	nodeUsage := map[string]Resources{}
	for _, m := range nm.Items {
		nodeUsage[m.Name] = Resources{CPUMilli: m.Usage.Cpu().MilliValue(), MemoryMiB: bytesToMiB(m.Usage.Memory().Value())}
	}
	for _, r := range nodes {
		r.Node.Usage, r.NoData = nodeUsage[r.ID], false
	}
	return nil
}

func (s *K8sScanner) listPods(ctx context.Context) ([]corev1.Pod, error) {
	var out []corev1.Pod
	opts := metav1.ListOptions{Limit: 500}
	for {
		l, err := s.client.CoreV1().Pods("").List(ctx, opts)
		if err != nil {
			return nil, err
		}
		out = append(out, l.Items...)
		if l.Continue == "" {
			return out, nil
		}
		opts.Continue = l.Continue
	}
}

type ownerRef struct{ kind, name string }

func (s *K8sScanner) replicaSetOwners(ctx context.Context) (map[string]ownerRef, error) {
	owners := map[string]ownerRef{}
	opts := metav1.ListOptions{Limit: 500}
	for {
		l, err := s.client.AppsV1().ReplicaSets("").List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, rs := range l.Items {
			ref := ownerRef{"ReplicaSet", rs.Name}
			if c := metav1.GetControllerOf(&rs); c != nil {
				ref = ownerRef{c.Kind, c.Name}
			}
			owners[rs.Namespace+"/"+rs.Name] = ref
		}
		if l.Continue == "" {
			return owners, nil
		}
		opts.Continue = l.Continue
	}
}

func (s *K8sScanner) hpaTargets(ctx context.Context) map[string]bool {
	out := map[string]bool{}
	l, err := s.client.AutoscalingV2().HorizontalPodAutoscalers("").List(ctx, metav1.ListOptions{})
	if err != nil {
		s.log.Debug("cannot list HPAs; HPA caveats disabled", "err", err)
		return out
	}
	for _, h := range l.Items {
		out[h.Namespace+"/"+h.Spec.ScaleTargetRef.Kind+"/"+h.Spec.ScaleTargetRef.Name] = true
	}
	return out
}

func resolveOwner(pod *corev1.Pod, rsOwners map[string]ownerRef) (kind, name string, ok bool) {
	c := metav1.GetControllerOf(pod)
	if c == nil {
		return "Pod", pod.Name, true
	}
	switch c.Kind {
	case "ReplicaSet":
		if o, found := rsOwners[pod.Namespace+"/"+c.Name]; found {
			return o.kind, o.name, true
		}
		return "ReplicaSet", c.Name, true
	case "Job", "CronJob":
		return "", "", false // short-lived; usage snapshots are misleading
	default:
		return c.Kind, c.Name, true
	}
}

func requestsOf(rl corev1.ResourceList) Resources {
	var r Resources
	if q, ok := rl[corev1.ResourceCPU]; ok {
		r.CPUMilli = q.MilliValue()
	}
	if q, ok := rl[corev1.ResourceMemory]; ok {
		r.MemoryMiB = bytesToMiB(q.Value())
	}
	return r
}

func bytesToMiB(b int64) int64 { return (b + (1<<20 - 1)) >> 20 }

func mergePodMetrics(into map[string]Resources, items []metricsv1beta1.PodMetrics) {
	for _, pm := range items {
		for _, c := range pm.Containers {
			k := pm.Namespace + "/" + pm.Name + "/" + c.Name
			cur := into[k]
			cur.CPUMilli = max(cur.CPUMilli, c.Usage.Cpu().MilliValue())
			cur.MemoryMiB = max(cur.MemoryMiB, bytesToMiB(c.Usage.Memory().Value()))
			into[k] = cur
		}
	}
}

// applyRollingPeaks merges this scan's usage with peaks seen in earlier scans
// (within retention). In `serve` mode this turns point-in-time metrics-server
// snapshots into a rolling 24h peak.
func (s *K8sScanner) applyRollingPeaks(now map[string]Resources) map[string]Resources {
	s.peaksMu.Lock()
	defer s.peaksMu.Unlock()
	t := time.Now()
	for k, u := range now {
		p := s.peaks[k]
		if u.CPUMilli >= p.usage.CPUMilli || t.Sub(p.cpuAt) > s.retention {
			p.usage.CPUMilli, p.cpuAt = u.CPUMilli, t
		}
		if u.MemoryMiB >= p.usage.MemoryMiB || t.Sub(p.memAt) > s.retention {
			p.usage.MemoryMiB, p.memAt = u.MemoryMiB, t
		}
		s.peaks[k] = p
		now[k] = p.usage
	}
	for k, p := range s.peaks {
		if t.Sub(p.cpuAt) > s.retention && t.Sub(p.memAt) > s.retention {
			delete(s.peaks, k)
		}
	}
	return now
}

func (s *K8sScanner) listNodes(ctx context.Context, podsByNode map[string][]*corev1.Pod) ([]*Resource, error) {
	nodes, err := s.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	if len(nodes.Items) == 0 {
		return nil, errors.New("no nodes visible")
	}
	var out []*Resource
	for _, n := range nodes.Items {
		_, cp := n.Labels["node-role.kubernetes.io/control-plane"]
		_, master := n.Labels["node-role.kubernetes.io/master"]
		ns := NodeSample{
			Cluster:       s.cluster,
			Name:          n.Name,
			InstanceType:  n.Labels["node.kubernetes.io/instance-type"],
			Zone:          n.Labels["topology.kubernetes.io/zone"],
			Allocatable:   requestsOf(n.Status.Allocatable),
			ControlPlane:  cp || master,
			Unschedulable: n.Spec.Unschedulable,
		}
		for _, p := range podsByNode[n.Name] {
			for _, c := range p.Spec.Containers {
				r := requestsOf(c.Resources.Requests)
				ns.Requested.CPUMilli += r.CPUMilli
				ns.Requested.MemoryMiB += r.MemoryMiB
			}
		}
		r := nodeResource(ns).setTags(n.Labels)
		r.NoData = true
		out = append(out, r)
	}
	return out, nil
}
