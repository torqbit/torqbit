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

// DefaultRightsizeParams returns production-safe defaults.
func DefaultRightsizeParams(p K8sPricing) RightsizeParams {
	return RightsizeParams{Pricing: p, HeadroomPercent: 25, MinCPUMilli: 10, MinMemoryMiB: 32, MinReductionPercent: 10}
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

// BuildK8sFindings groups samples per workload container, takes the peak
// usage across replicas and samples, and emits rightsizing findings.
func BuildK8sFindings(samples []ContainerSample, p RightsizeParams) []WasteFinding {
	type agg struct {
		sample   ContainerSample
		peak     Resources
		requests Resources
		pods     map[string]struct{}
	}
	groups := map[workloadKey]*agg{}
	var order []workloadKey
	for _, s := range samples {
		k := workloadKey{s.Namespace, s.OwnerKind, s.OwnerName, s.Container}
		g, ok := groups[k]
		if !ok {
			g = &agg{sample: s, pods: map[string]struct{}{}}
			groups[k] = g
			order = append(order, k)
		}
		g.pods[s.Pod] = struct{}{}
		g.peak.CPUMilli = max(g.peak.CPUMilli, s.Usage.CPUMilli)
		g.peak.MemoryMiB = max(g.peak.MemoryMiB, s.Usage.MemoryMiB)
		g.requests.CPUMilli = max(g.requests.CPUMilli, s.Requests.CPUMilli)
		g.requests.MemoryMiB = max(g.requests.MemoryMiB, s.Requests.MemoryMiB)
		g.sample.HasHPA = g.sample.HasHPA || s.HasHPA
	}

	var out []WasteFinding
	for _, k := range order {
		g := groups[k]
		cur := g.requests
		if cur.CPUMilli == 0 && cur.MemoryMiB == 0 {
			continue // BestEffort pods reserve nothing
		}
		rec := RecommendRequests(cur, g.peak, p)
		if reductionPct(cur.CPUMilli, rec.CPUMilli) < p.MinReductionPercent &&
			reductionPct(cur.MemoryMiB, rec.MemoryMiB) < p.MinReductionPercent {
			continue
		}
		replicas := len(g.pods)
		curCost := MonthlyCost(cur, p.Pricing) * float64(replicas)
		saving := curCost - MonthlyCost(rec, p.Pricing)*float64(replicas)
		if saving <= 0 {
			continue
		}
		s := g.sample
		reason := fmt.Sprintf("Peak usage across %d replica(s) plus %.0f%% headroom is well below requests.", replicas, p.HeadroomPercent)
		if s.HasHPA {
			reason += " An HPA scales this workload: utilization targets are relative to requests, so lowering requests raises reported utilization and may add replicas; adjust the HPA target with this change."
		}
		f := WasteFinding{
			ID:                fmt.Sprintf("k8s/%s/%s/%s/%s", s.Namespace, strings.ToLower(s.OwnerKind), s.OwnerName, s.Container),
			Provider:          ProviderK8s,
			Category:          CategoryPodRightsizing,
			Account:           s.Cluster,
			Namespace:         s.Namespace,
			ResourceType:      s.OwnerKind,
			ResourceID:        s.OwnerName,
			ResourceName:      fmt.Sprintf("%s/%s [%s]", strings.ToLower(s.OwnerKind), s.OwnerName, s.Container),
			Current:           fmt.Sprintf("cpu %s, mem %s", FormatCPU(cur.CPUMilli), FormatMem(cur.MemoryMiB)),
			Recommended:       fmt.Sprintf("cpu %s, mem %s", FormatCPU(rec.CPUMilli), FormatMem(rec.MemoryMiB)),
			Utilization:       fmt.Sprintf("cpu %s / mem %s peak", pct(g.peak.CPUMilli, cur.CPUMilli), pct(g.peak.MemoryMiB, cur.MemoryMiB)),
			Reason:            reason,
			MonthlyCostUSD:    curCost,
			MonthlySavingsUSD: saving,
			Metrics: map[string]float64{
				"replicas":          float64(replicas),
				"peak_cpu_milli":    float64(g.peak.CPUMilli),
				"peak_memory_mib":   float64(g.peak.MemoryMiB),
				"request_cpu_milli": float64(cur.CPUMilli),
				"request_mem_mib":   float64(cur.MemoryMiB),
			},
		}
		f.Actions = k8sActions(s, cur, rec)
		out = append(out, f)
	}
	return out
}

func k8sActions(s ContainerSample, cur, rec Resources) []DownsizeAction {
	switch s.OwnerKind {
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet":
	default:
		return []DownsizeAction{{
			Kind:        ActionConfig,
			Description: fmt.Sprintf("Update the %s that owns pod %s to request cpu=%s memory=%s", s.OwnerKind, s.Pod, FormatCPU(rec.CPUMilli), FormatMem(rec.MemoryMiB)),
		}}
	}
	cmd := fmt.Sprintf("kubectl -n %s set resources %s/%s -c %s --requests=cpu=%s,memory=%s",
		shellQuote(s.Namespace), strings.ToLower(s.OwnerKind), shellQuote(s.OwnerName), shellQuote(s.Container),
		FormatCPU(rec.CPUMilli), FormatMem(rec.MemoryMiB))
	return []DownsizeAction{{
		Kind:        ActionK8sPatch,
		Description: fmt.Sprintf("Lower %s requests on %s/%s", s.Container, strings.ToLower(s.OwnerKind), s.OwnerName),
		Command:     cmd,
		Patch: &K8sPatch{
			Namespace: s.Namespace, Kind: s.OwnerKind, Name: s.OwnerName, Container: s.Container,
			Current: cur, Recommended: rec,
		},
	}}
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

// Node consolidation thresholds.
const (
	nodeLowRequestPct = 30.0
	nodeLowUsagePct   = 30.0
	// nodeTargetFill caps how full the remaining nodes may get (requests).
	nodeTargetFill = 0.80
)

// FindNodeConsolidation finds nodes whose pods fit on the remaining nodes.
// It removes nodes greedily (emptiest first) while the rest of the cluster
// stays below nodeTargetFill of allocatable in both CPU and memory.
func FindNodeConsolidation(nodes []NodeSample, p K8sPricing) []WasteFinding {
	var candidates []NodeSample
	pool := make([]NodeSample, 0, len(nodes))
	for _, n := range nodes {
		if n.ControlPlane || n.Unschedulable || n.Allocatable.CPUMilli == 0 || n.Allocatable.MemoryMiB == 0 {
			continue
		}
		pool = append(pool, n)
		reqCPU := float64(n.Requested.CPUMilli) / float64(n.Allocatable.CPUMilli) * 100
		reqMem := float64(n.Requested.MemoryMiB) / float64(n.Allocatable.MemoryMiB) * 100
		useCPU := float64(n.Usage.CPUMilli) / float64(n.Allocatable.CPUMilli) * 100
		useMem := float64(n.Usage.MemoryMiB) / float64(n.Allocatable.MemoryMiB) * 100
		if reqCPU < nodeLowRequestPct && reqMem < nodeLowRequestPct && useCPU < nodeLowUsagePct && useMem < nodeLowUsagePct {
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
			spareCPU += int64(float64(n.Allocatable.CPUMilli)*nodeTargetFill) - n.Requested.CPUMilli
			spareMem += int64(float64(n.Allocatable.MemoryMiB)*nodeTargetFill) - n.Requested.MemoryMiB
		}
		spareCPU -= movedCPU
		spareMem -= movedMem
		if remaining == 0 || spareCPU < c.Requested.CPUMilli || spareMem < c.Requested.MemoryMiB {
			continue
		}
		removed[c.Name] = true
		movedCPU += c.Requested.CPUMilli
		movedMem += c.Requested.MemoryMiB
		cost := MonthlyCost(c.Allocatable, p)
		it := c.InstanceType
		if it == "" {
			it = "node"
		}
		out = append(out, WasteFinding{
			ID:           "k8s/node/" + c.Name,
			Provider:     ProviderK8s,
			Category:     CategoryNodeIdle,
			Account:      c.Cluster,
			Region:       c.Zone,
			ResourceType: "Node",
			ResourceID:   c.Name,
			ResourceName: c.Name,
			Current:      fmt.Sprintf("%s (%s cpu, %s mem)", it, FormatCPU(c.Allocatable.CPUMilli), FormatMem(c.Allocatable.MemoryMiB)),
			Recommended:  "drain and remove",
			Utilization: fmt.Sprintf("requests cpu %s / mem %s, usage cpu %s / mem %s",
				pct(c.Requested.CPUMilli, c.Allocatable.CPUMilli), pct(c.Requested.MemoryMiB, c.Allocatable.MemoryMiB),
				pct(c.Usage.CPUMilli, c.Allocatable.CPUMilli), pct(c.Usage.MemoryMiB, c.Allocatable.MemoryMiB)),
			Reason:            fmt.Sprintf("Its pods fit on the remaining nodes while keeping them under %.0f%% requested. If cluster-autoscaler or Karpenter manages this pool, lower the pool minimum instead of draining by hand.", nodeTargetFill*100),
			MonthlyCostUSD:    cost,
			MonthlySavingsUSD: cost,
			Actions: []DownsizeAction{{
				Kind:        ActionCLI,
				Description: "Cordon and drain the node, then remove it from its node pool",
				Command:     fmt.Sprintf("kubectl cordon %s && kubectl drain %s --ignore-daemonsets --delete-emptydir-data --timeout=10m", shellQuote(c.Name), shellQuote(c.Name)),
			}},
		})
	}
	return out
}

// ---------------------------------------------------------------------------
// Live scanner.
// ---------------------------------------------------------------------------

// K8sScanner reads pods, workloads, nodes and metrics.k8s.io. It needs only
// get/list on those resources (see deploy/helm ClusterRole).
type K8sScanner struct {
	cfg    config.K8sAuditConfig
	params RightsizeParams
	log    *slog.Logger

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

// NewK8sScanner builds a scanner. Clients are created lazily on first Scan.
func NewK8sScanner(cfg config.K8sAuditConfig, p K8sPricing, log *slog.Logger) *K8sScanner {
	params := DefaultRightsizeParams(p)
	params.HeadroomPercent = cfg.HeadroomPercent
	if cfg.MinCPUMillicores > 0 {
		params.MinCPUMilli = cfg.MinCPUMillicores
	}
	if cfg.MinMemoryMiB > 0 {
		params.MinMemoryMiB = cfg.MinMemoryMiB
	}
	if log == nil {
		log = slog.Default()
	}
	return &K8sScanner{cfg: cfg, params: params, log: log, peaks: map[string]peakEntry{}, retention: 24 * time.Hour}
}

// NewK8sScannerWithClients injects clients (tests, embedding).
func NewK8sScannerWithClients(cfg config.K8sAuditConfig, p K8sPricing, client kubernetes.Interface, mc metricsclient.Interface, cluster string) *K8sScanner {
	s := NewK8sScanner(cfg, p, nil)
	s.initOnce.Do(func() { s.client, s.metrics, s.cluster = client, mc, cluster })
	return s
}

// Name implements Scanner.
func (s *K8sScanner) Name() Provider { return ProviderK8s }

// Detect implements Scanner.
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

// Scan implements Scanner.
func (s *K8sScanner) Scan(ctx context.Context) ([]WasteFinding, error) {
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

	samples := s.cfg.Samples
	if samples < 1 {
		samples = 1
	}
	usage := map[string]Resources{} // ns/pod/container -> peak this scan
	for i := 0; i < samples; i++ {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(s.cfg.SampleInterval):
			}
		}
		pm, err := s.metrics.MetricsV1beta1().PodMetricses("").List(ctx, metav1.ListOptions{})
		if err != nil {
			return nil, fmt.Errorf("metrics.k8s.io unavailable (is metrics-server installed?): %w", err)
		}
		mergePodMetrics(usage, pm.Items)
	}
	usage = s.applyRollingPeaks(usage)

	var cs []ContainerSample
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
		for _, c := range pod.Spec.Containers {
			u, seen := usage[pod.Namespace+"/"+pod.Name+"/"+c.Name]
			if !seen {
				continue // no metrics yet (pod just started)
			}
			cs = append(cs, ContainerSample{
				Cluster: s.cluster, Namespace: pod.Namespace, OwnerKind: kind, OwnerName: name,
				Pod: pod.Name, Container: c.Name,
				Requests: requestsOf(c.Resources.Requests),
				Usage:    u,
				HasHPA:   hpas[pod.Namespace+"/"+kind+"/"+name],
			})
		}
	}
	findings := BuildK8sFindings(cs, s.params)

	nodeFindings, err := s.scanNodes(ctx, podsByNode)
	if err != nil {
		s.log.Warn("node consolidation analysis skipped", "err", err)
	}
	return append(findings, nodeFindings...), nil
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

func (s *K8sScanner) scanNodes(ctx context.Context, podsByNode map[string][]*corev1.Pod) ([]WasteFinding, error) {
	nodes, err := s.client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	nm, err := s.metrics.MetricsV1beta1().NodeMetricses().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	usage := map[string]Resources{}
	for _, m := range nm.Items {
		usage[m.Name] = Resources{CPUMilli: m.Usage.Cpu().MilliValue(), MemoryMiB: bytesToMiB(m.Usage.Memory().Value())}
	}
	var samples []NodeSample
	for _, n := range nodes.Items {
		_, cp := n.Labels["node-role.kubernetes.io/control-plane"]
		_, master := n.Labels["node-role.kubernetes.io/master"]
		ns := NodeSample{
			Cluster:       s.cluster,
			Name:          n.Name,
			InstanceType:  n.Labels["node.kubernetes.io/instance-type"],
			Zone:          n.Labels["topology.kubernetes.io/zone"],
			Allocatable:   requestsOf(n.Status.Allocatable),
			Usage:         usage[n.Name],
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
		samples = append(samples, ns)
	}
	if len(samples) == 0 {
		return nil, errors.New("no nodes visible")
	}
	return FindNodeConsolidation(samples, s.params.Pricing), nil
}
