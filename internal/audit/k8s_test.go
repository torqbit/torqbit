package audit

import (
	"math"
	"strings"
	"testing"
)

var testPricing = K8sPricing{VCPUHourUSD: 0.04, GiBHourUSD: 0.005}

func approx(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 0.01 {
		t.Fatalf("%s = %.4f, want %.4f", name, got, want)
	}
}

func TestRecommendRequestsAppliesHeadroomAndRounding(t *testing.T) {
	p := DefaultRightsizeParams(testPricing) // 25% headroom
	got := RecommendRequests(Resources{2000, 4096}, Resources{301, 801}, p)
	// 301m * 1.25 = 376.25 -> 377 -> rounded up to 5m = 380m
	// 801Mi * 1.25 = 1001.25 -> 1002 -> rounded up to 4Mi = 1004Mi
	if got != (Resources{380, 1004}) {
		t.Fatalf("got %+v", got)
	}
}

func TestRecommendRequestsNeverUpsizesAndRespectsFloors(t *testing.T) {
	p := DefaultRightsizeParams(testPricing)
	if got := RecommendRequests(Resources{500, 512}, Resources{900, 1000}, p); got != (Resources{500, 512}) {
		t.Fatalf("must not raise requests above current: %+v", got)
	}
	if got := RecommendRequests(Resources{500, 512}, Resources{0, 1}, p); got != (Resources{10, 32}) {
		t.Fatalf("floors not applied: %+v", got)
	}
	if got := RecommendRequests(Resources{0, 512}, Resources{100, 100}, p); got.CPUMilli != 0 {
		t.Fatalf("unset CPU request must stay unset: %+v", got)
	}
}

func TestMonthlyCost(t *testing.T) {
	// 1 vCPU + 1 GiB for 730h
	approx(t, "cost", MonthlyCost(Resources{1000, 1024}, testPricing), (0.04+0.005)*730)
}

func TestBuildK8sFindingsUsesPeakAcrossReplicas(t *testing.T) {
	p := DefaultRightsizeParams(testPricing)
	samples := []ContainerSample{
		{Namespace: "shop", OwnerKind: "Deployment", OwnerName: "api", Pod: "api-1", Container: "app", Requests: Resources{2000, 4096}, Usage: Resources{200, 500}},
		{Namespace: "shop", OwnerKind: "Deployment", OwnerName: "api", Pod: "api-2", Container: "app", Requests: Resources{2000, 4096}, Usage: Resources{400, 700}},
		{Namespace: "shop", OwnerKind: "Deployment", OwnerName: "api", Pod: "api-2", Container: "app", Requests: Resources{2000, 4096}, Usage: Resources{300, 900}}, // 2nd sample
	}
	fs := BuildK8sFindings(samples, p)
	if len(fs) != 1 {
		t.Fatalf("want 1 finding, got %d", len(fs))
	}
	f := fs[0]
	rec := RecommendRequests(Resources{2000, 4096}, Resources{400, 900}, p) // peak per dimension
	if f.Actions[0].Patch.Recommended != rec {
		t.Fatalf("recommended %+v, want %+v", f.Actions[0].Patch.Recommended, rec)
	}
	wantSaving := (MonthlyCost(Resources{2000, 4096}, testPricing) - MonthlyCost(rec, testPricing)) * 2 // 2 replicas
	approx(t, "savings", f.MonthlySavingsUSD, wantSaving)
	if f.Metrics["replicas"] != 2 {
		t.Fatalf("replicas = %v", f.Metrics["replicas"])
	}
	if !strings.Contains(f.Actions[0].Command, "kubectl -n shop set resources deployment/api -c app --requests=cpu=500m,memory=1128Mi") {
		t.Fatalf("command = %s", f.Actions[0].Command)
	}
}

func TestBuildK8sFindingsSkipsRightSizedAndBestEffort(t *testing.T) {
	p := DefaultRightsizeParams(testPricing)
	samples := []ContainerSample{
		{Namespace: "a", OwnerKind: "Deployment", OwnerName: "ok", Pod: "p", Container: "c", Requests: Resources{250, 256}, Usage: Resources{195, 200}},
		{Namespace: "a", OwnerKind: "Deployment", OwnerName: "be", Pod: "p", Container: "c", Requests: Resources{}, Usage: Resources{100, 100}},
	}
	if fs := BuildK8sFindings(samples, p); len(fs) != 0 {
		t.Fatalf("expected no findings, got %+v", fs)
	}
}

func TestHPAWarningAndBarePods(t *testing.T) {
	p := DefaultRightsizeParams(testPricing)
	fs := BuildK8sFindings([]ContainerSample{
		{Namespace: "a", OwnerKind: "Deployment", OwnerName: "web", Pod: "w", Container: "c", Requests: Resources{1000, 1024}, Usage: Resources{50, 50}, HasHPA: true},
		{Namespace: "a", OwnerKind: "Pod", OwnerName: "debug", Pod: "debug", Container: "c", Requests: Resources{1000, 1024}, Usage: Resources{50, 50}},
	}, p)
	if len(fs) != 2 {
		t.Fatalf("got %d findings", len(fs))
	}
	for _, f := range fs {
		switch f.ResourceID {
		case "web":
			if !strings.Contains(f.Reason, "HPA") {
				t.Fatal("HPA caveat missing")
			}
		case "debug":
			if f.Actions[0].Kind != ActionConfig || f.Actions[0].Patch != nil {
				t.Fatal("bare pods cannot be patched in place")
			}
		}
	}
}

func TestNodeConsolidationKeepsCapacity(t *testing.T) {
	alloc := Resources{4000, 16384}
	nodes := []NodeSample{
		{Name: "busy-1", Allocatable: alloc, Requested: Resources{2800, 11000}, Usage: Resources{2000, 9000}},
		{Name: "busy-2", Allocatable: alloc, Requested: Resources{2600, 10000}, Usage: Resources{1800, 8000}},
		{Name: "idle-1", Allocatable: alloc, Requested: Resources{400, 1000}, Usage: Resources{100, 800}},
		{Name: "idle-2", Allocatable: alloc, Requested: Resources{600, 2000}, Usage: Resources{200, 1000}},
		{Name: "cp", Allocatable: alloc, Requested: Resources{100, 100}, Usage: Resources{50, 50}, ControlPlane: true},
	}
	fs := FindNodeConsolidation(nodes, testPricing)
	// spare on busy nodes at 80% fill: cpu (3200-2800)+(3200-2600)=1000, mem (13107-11000)+(13107-10000)=5214
	// idle-1 (400m/1000Mi) fits using idle-2 + busy nodes; after that idle-2 (600m/2000Mi) must fit on busy
	// nodes alone, minus idle-1's load: cpu 1000-400=600 >= 600, mem 5214-1000 >= 2000 -> both removable.
	if len(fs) != 2 || fs[0].ResourceID != "idle-1" || fs[1].ResourceID != "idle-2" {
		ids := []string{}
		for _, f := range fs {
			ids = append(ids, f.ResourceID)
		}
		t.Fatalf("got %v", ids)
	}
	approx(t, "node savings", fs[0].MonthlySavingsUSD, MonthlyCost(alloc, testPricing))
}

func TestNodeConsolidationStopsWhenFull(t *testing.T) {
	alloc := Resources{4000, 16384}
	nodes := []NodeSample{
		{Name: "full", Allocatable: alloc, Requested: Resources{3200, 13000}, Usage: Resources{3000, 12000}},
		{Name: "idle", Allocatable: alloc, Requested: Resources{500, 1000}, Usage: Resources{100, 500}},
	}
	if fs := FindNodeConsolidation(nodes, testPricing); len(fs) != 0 {
		t.Fatalf("no spare capacity, expected no findings: %+v", fs)
	}
}

func TestFormatQuantities(t *testing.T) {
	for in, want := range map[int64]string{250: "250m", 1000: "1", 2500: "2500m"} {
		if got := FormatCPU(in); got != want {
			t.Errorf("FormatCPU(%d) = %s", in, got)
		}
	}
	for in, want := range map[int64]string{512: "512Mi", 2048: "2Gi", 1500: "1500Mi"} {
		if got := FormatMem(in); got != want {
			t.Errorf("FormatMem(%d) = %s", in, got)
		}
	}
}
