// Package helm tests the chart by rendering it with the helm command.
package helm

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	netv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/torqbit/torqbit/internal/config"
)

func helm(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		if os.Getenv("CI") != "" {
			t.Fatal("helm is not installed")
		}
		t.Skip("helm is not installed")
	}
	cmd := exec.Command("helm", args...)
	// Tests must never reach the cluster of whoever runs them.
	cmd.Env = append(os.Environ(), "KUBECONFIG="+filepath.Join(t.TempDir(), "none"), "HELM_KUBEAPISERVER=http://127.0.0.1:1")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

type chart struct {
	t       *testing.T
	objects []runtime.Object
}

// render fails on fields that Kubernetes does not know.
func render(t *testing.T, args ...string) chart {
	t.Helper()
	out, err := helm(t, append([]string{"template", "torqbit", "torqbit", "--namespace", "finops"}, args...)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	c := chart{t: t}
	dec := serializer.NewCodecFactory(scheme.Scheme, serializer.EnableStrict).UniversalDeserializer()
	for _, doc := range strings.Split(out, "\n---\n") {
		if !strings.Contains(doc, "kind:") || strings.Contains(doc, "kind: ServiceMonitor") {
			continue
		}
		o, _, err := dec.Decode([]byte(strings.TrimPrefix(doc, "---\n")), nil, nil)
		if err != nil {
			t.Fatalf("%v\n%s", err, doc)
		}
		c.objects = append(c.objects, o)
	}
	return c
}

func all[T runtime.Object](c chart) (out []T) {
	for _, o := range c.objects {
		if x, ok := o.(T); ok {
			out = append(out, x)
		}
	}
	return out
}

func (c chart) config() *config.Config {
	c.t.Helper()
	p := filepath.Join(c.t.TempDir(), "quotas.yaml")
	if err := os.WriteFile(p, []byte(all[*corev1.ConfigMap](c)[0].Data["quotas.yaml"]), 0o600); err != nil {
		c.t.Fatal(err)
	}
	cfg, err := config.Load(p, true)
	if err != nil {
		c.t.Fatal(err)
	}
	return cfg
}

func (c chart) volume(name string) *corev1.Volume {
	vs := all[*appsv1.Deployment](c)[0].Spec.Template.Spec.Volumes
	if i := slices.IndexFunc(vs, func(v corev1.Volume) bool { return v.Name == name }); i >= 0 {
		return &vs[i]
	}
	return nil
}

func TestDefaults(t *testing.T) {
	c := render(t)
	if n := len(all[*netv1.Ingress](c)); n != 0 {
		t.Error("the ingress must be off by default")
	}
	if n := len(all[*corev1.PersistentVolumeClaim](c)); n != 0 {
		t.Error("persistence must be off by default")
	}
	cfg := c.config()
	if s := cfg.Server; s.DataDir != "/var/lib/torqbit" || s.Listen != ":8081" || s.AdminPasswordFile != "/etc/torqbit-admin/password" || s.LicenseFile != "" {
		t.Errorf("server %+v", s)
	}
	if cfg.Telemetry.MetricsListen != ":9090" {
		t.Errorf("metrics %q", cfg.Telemetry.MetricsListen)
	}
	for _, s := range all[*corev1.Service](c) {
		for _, p := range s.Spec.Ports {
			if p.Port == 8080 || p.Name == "gateway" {
				t.Errorf("service %s still exposes the removed gateway", s.Name)
			}
		}
	}
	if v := c.volume("state"); v == nil || v.EmptyDir == nil {
		t.Errorf("the data directory must be writable: %+v", v)
	}
	secrets := all[*corev1.Secret](c)
	if len(secrets) != 1 || len(secrets[0].Data["password"]) != 32 || c.volume("admin").Secret.SecretName != secrets[0].Name {
		t.Error("no usable admin password")
	}
	for _, s := range all[*corev1.Service](c) {
		for _, p := range s.Spec.Ports {
			if (p.Name == "ui") != (s.Name == "torqbit-ui") {
				t.Errorf("service %s has port %s", s.Name, p.Name)
			}
		}
	}

	// Torqbit reads clouds and AI servers, nothing in the cluster.
	if n := len(all[*rbacv1.ClusterRole](c)) + len(all[*rbacv1.ClusterRoleBinding](c)) + len(all[*rbacv1.Role](c)); n != 0 {
		t.Errorf("the chart grants %d cluster roles", n)
	}
	pod := all[*appsv1.Deployment](c)[0].Spec.Template.Spec
	if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
		t.Error("the pod gets a Kubernetes API token it does not need")
	}
	sc := pod.Containers[0].SecurityContext
	if !*pod.SecurityContext.RunAsNonRoot || !*sc.ReadOnlyRootFilesystem || *sc.AllowPrivilegeEscalation || !slices.Contains(sc.Capabilities.Drop, "ALL") {
		t.Error("the pod is less locked down than before")
	}
}

func TestEverythingOn(t *testing.T) {
	c := render(t, "--set", "persistence.enabled=true,persistence.size=5Gi,ui.adminSecret.name=my-admin,ui.adminSecret.key=pw,license.secret.name=my-license",
		"--set", "ingress.enabled=true,ingress.host=torqbit.example.com,ingress.className=nginx,ingress.tls[0].secretName=tls,ingress.tls[0].hosts[0]=torqbit.example.com",
		"--set", "config.server.rules_dir=/rules,extraVolumes[0].name=rules,extraVolumes[0].configMap.name=rules,extraVolumeMounts[0].name=rules,extraVolumeMounts[0].mountPath=/rules",
		"--set", "serviceMonitor.enabled=true")
	if n := len(all[*corev1.Secret](c)); n != 0 {
		t.Error("a Secret was created although one exists")
	}
	if v := c.volume("admin").Secret; v.SecretName != "my-admin" || v.Items[0].Key != "pw" || v.Items[0].Path != "password" {
		t.Errorf("admin %+v", v)
	}
	if v := c.volume("license").Secret; v.SecretName != "my-license" || v.Items[0].Path != "license" {
		t.Errorf("license %+v", v)
	}
	if v := c.volume("state"); v.PersistentVolumeClaim == nil || v.PersistentVolumeClaim.ClaimName != all[*corev1.PersistentVolumeClaim](c)[0].Name {
		t.Errorf("state %+v", v)
	}
	cfg := c.config()
	if s := cfg.Server; s.LicenseFile != "/etc/torqbit-license/license" || s.RulesDir != "/rules" || s.DataDir != "/var/lib/torqbit" {
		t.Errorf("server %+v", s)
	}
	// Every mount needs its volume.
	for _, m := range all[*appsv1.Deployment](c)[0].Spec.Template.Spec.Containers[0].VolumeMounts {
		if c.volume(m.Name) == nil {
			t.Errorf("no volume %s", m.Name)
		}
	}
	backend := all[*netv1.Ingress](c)[0].Spec.Rules[0].HTTP.Paths[0].Backend.Service
	if backend.Name != "torqbit-ui" || backend.Port.Name != "ui" {
		t.Errorf("the ingress leads to %+v", backend)
	}
}

func TestWithoutUI(t *testing.T) {
	c := render(t, "--set", "ui.enabled=false,replicaCount=3")
	if len(all[*corev1.Secret](c)) != 0 || len(all[*corev1.Service](c)) != 1 || c.volume("state") != nil || c.volume("admin") != nil || c.config().Server.DataDir != "" {
		t.Error("parts of the web interface are left")
	}
}

func TestRejected(t *testing.T) {
	for set, want := range map[string]string{
		"replicaCount=2":                        "set replicaCount to 1",
		"ingress.enabled=true":                  "ingress.host is required",
		"ingress.enabled=true,ui.enabled=false": "needs ui.enabled",
	} {
		if out, err := helm(t, "template", "torqbit", "torqbit", "--set", set); err == nil || !strings.Contains(out, want) {
			t.Errorf("%s: %v\n%s", set, err, out)
		}
	}
	if out, err := helm(t, "lint", "--strict", "torqbit"); err != nil {
		t.Errorf("lint: %s", out)
	}
}

func TestLongReleaseName(t *testing.T) {
	c := render(t, "--set", "fullnameOverride="+strings.Repeat("a", 63))
	for _, s := range all[*corev1.Service](c) {
		if len(s.Name) > 63 {
			t.Errorf("%d characters in %s", len(s.Name), s.Name)
		}
	}
}

// notes renders NOTES.txt, which only "helm install" prints, and that needs a
// cluster. A copy of the chart includes it in a ConfigMap instead.
func notes(t *testing.T, args ...string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "torqbit")
	if err := os.CopyFS(dir, os.DirFS("torqbit")); err != nil {
		t.Fatal(err)
	}
	const wrapper = `{kind: ConfigMap, apiVersion: v1, data: {notes: {{ include (print .Template.BasePath "/NOTES.txt") . | toJson }}}}`
	if err := os.WriteFile(filepath.Join(dir, "templates", "notes.yaml"), []byte(wrapper), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := helm(t, append([]string{"template", "torqbit", dir, "--namespace", "finops", "--show-only", "templates/notes.yaml"}, args...)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	o, _, err := scheme.Codecs.UniversalDeserializer().Decode([]byte(strings.TrimPrefix(out, "---\n")), nil, nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return o.(*corev1.ConfigMap).Data["notes"]
}

func TestNotes(t *testing.T) {
	n := notes(t)
	if !strings.Contains(n, `get secret torqbit-admin -o go-template='{{index .data "password" | base64decode}}'`) ||
		!strings.Contains(n, "port-forward svc/torqbit-ui 8081:8081") || !strings.Contains(n, "Persistence is off") || strings.Contains(n, "v1/audit") {
		t.Error(n)
	}
	n = notes(t, "--set", "ingress.enabled=true,ingress.host=t.example.com,ingress.tls[0].secretName=x,persistence.enabled=true")
	if !strings.Contains(n, "https://t.example.com") || strings.Contains(n, "Persistence is off") {
		t.Error(n)
	}
	if n = notes(t, "--set", "ui.enabled=false"); !strings.Contains(n, "/torqbit/v1/audit") || strings.Contains(n, "Admin password") {
		t.Error(n)
	}
}
