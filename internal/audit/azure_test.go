package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/arm"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/cloud"
	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"

	"github.com/torqbit/torqbit/internal/config"
)

func TestParseAndDownsizeAzureSize(t *testing.T) {
	s, ok := ParseAzureSize("Standard_E16ads_v5")
	if !ok || s.Family != "E" || s.VCPUs != 16 || s.Features != "ads" || s.Version != "_v5" {
		t.Fatalf("parse: %+v %v", s, ok)
	}
	cases := []struct {
		in    string
		steps int
		want  string
		ok    bool
	}{
		{"Standard_D16s_v5", 1, "Standard_D8s_v5", true},
		{"Standard_E8s_v5", 2, "Standard_E2s_v5", true},
		{"Standard_D2s_v5", 1, "", false},           // floor
		{"Standard_B2ms", 1, "Standard_B1ms", true}, // original B-series has 1-vCPU sizes
		{"Standard_D48s_v5", 1, "", false},          // not a power of two
		{"Standard_E8-4s_v5", 1, "", false},         // constrained vCPU
		{"Standard_D4ds_v4", 1, "Standard_D2ds_v4", true},
	}
	for _, c := range cases {
		got, ok := DownsizeAzureSize(c.in, c.steps)
		if got != c.want || ok != c.ok {
			t.Errorf("DownsizeAzureSize(%s, %d) = %q, %v", c.in, c.steps, got, ok)
		}
	}
}

// Sizes from a real subscription that were mis-handled before.
func TestAzureDownsizeRealSizes(t *testing.T) {
	cases := []struct {
		in    string
		steps int
		want  string
		why   string
	}{
		// B-series v2 starts at 2 vCPUs: B1als_v2, B1ts_v2 and B1as_v2 do not exist.
		{"Standard_B2als_v2", 1, "", skipSmallest},
		{"Standard_B2ts_v2", 2, "", skipSmallest},
		{"Standard_B4as_v2", 2, "Standard_B2as_v2", ""},
		{"Standard_B8as_v2", 1, "Standard_B4as_v2", ""},
		{"Standard_B8s_v2", 2, "Standard_B2s_v2", ""},
		{"Standard_B1ms", 1, "", skipSmallest},
		// Dv2 / DSv2 names number the size, not the vCPUs.
		{"Standard_DS12_v2", 1, "Standard_DS11_v2", ""},
		{"Standard_DS12_v2", 2, "Standard_DS11_v2", ""}, // only one step left
		{"Standard_DS14_v2", 2, "Standard_DS12_v2", ""},
		{"Standard_DS11_v2", 1, "", skipSmallest},
		{"Standard_D4_v2", 1, "Standard_D3_v2", ""}, // 8 -> 4 vCPUs, not "D2"
		{"Standard_D15_v2", 1, "Standard_D14_v2", ""},
		{"Standard_D2_v2", 1, "", skipSmallest},
		// 2-vCPU sizes stay put.
		{"Standard_D2s_v3", 1, "", skipSmallest},
		{"Standard_E2as_v5", 2, "", skipSmallest},
		{"Standard_D4s_v3", 1, "Standard_D2s_v3", ""},
		{"Standard_D8ds_v4", 2, "Standard_D2ds_v4", ""},
		{"Standard_D48s_v5", 1, "", skipNotHalvable},
		{"Standard_A2_v2", 1, "", skipSmallest},
		{"Standard_NC6s_v3", 1, "", skipNotHalvable},
	}
	for _, c := range cases {
		got, why := azureDownsize(c.in, c.steps)
		if got != c.want || why != c.why {
			t.Errorf("azureDownsize(%s, %d) = %q, %q; want %q, %q", c.in, c.steps, got, why, c.want, c.why)
		}
	}
	// Unpriced series are reported as unknown before any sizing is attempted.
	for _, size := range []string{"Standard_A2_v2", "Standard_NC6s_v3", "Standard_E8-4s_v5"} {
		if _, why := azureVMFinding("s", "eastus", "rg", "vm", size, VMCPU{Avg: 1, P95Hourly: 2, MaxHourly: 5, Max1m: 50}, 7); why != skipUnknownSize {
			t.Errorf("%s: reason %q", size, why)
		}
	}
	if _, why := azureVMFinding("s", "eastus", "rg", "vm", "Standard_D8s_v5", VMCPU{Avg: 3, P95Hourly: 35, MaxHourly: 45, Max1m: 99}, 7); why != skipPeakCPU {
		t.Errorf("peak CPU reason %q", why)
	}
}

// Hourly CPU from a real subscription (7 days, 168 hourly points). Before,
// sizing used Azure's per-hour Maximum (busiest minute), which is 45-100% on
// almost every VM, so none of these were flagged.
func TestAzureVMStepsRealData(t *testing.T) {
	cases := []struct {
		vm, size string
		cpu      VMCPU
		want     string
		why      string
	}{
		{"demo-machine", "Standard_D8s_v3", VMCPU{Avg: 1.4, P95Hourly: 1.3, MaxHourly: 40.3, Max1m: 99.6}, "Standard_D4s_v3", ""}, // one busy hour: halve only
		{"development-databricks-machine", "Standard_D8as_v5", VMCPU{Avg: 1.9, P95Hourly: 13.2, MaxHourly: 26.3, Max1m: 44.8}, "Standard_D4as_v5", ""},
		{"sandbox13-machine", "Standard_B4as_v2", VMCPU{Avg: 3.3, P95Hourly: 3.5, MaxHourly: 4.4, Max1m: 64.9}, "Standard_B2as_v2", ""},
		{"sandbox14-machine", "Standard_B4as_v2", VMCPU{Avg: 0.6, P95Hourly: 0.7, MaxHourly: 2.9, Max1m: 79.2}, "Standard_B2as_v2", ""},
		{"sandbox15-machine", "Standard_DS12_v2", VMCPU{Avg: 4.7, P95Hourly: 6.2, MaxHourly: 9.6, Max1m: 69.9}, "Standard_DS11_v2", ""},
		{"sandbox2-machine", "Standard_D4s_v3", VMCPU{Avg: 1.2, P95Hourly: 1.4, MaxHourly: 4.4, Max1m: 69.4}, "Standard_D2s_v3", ""},
		{"sandbox8-machine", "Standard_D4s_v5", VMCPU{Avg: 3.2, P95Hourly: 3.4, MaxHourly: 12.0, Max1m: 84.8}, "Standard_D2s_v5", ""},
		{"sandbox6-machine", "Standard_D2s_v3", VMCPU{Avg: 1.8, P95Hourly: 3.9, MaxHourly: 9.2, Max1m: 99.3}, "", skipSmallest},
		{"vm-netbird", "Standard_B2als_v2", VMCPU{Avg: 0.4, P95Hourly: 0.4, MaxHourly: 0.6, Max1m: 21.5}, "", skipSmallest},
		{"vm-opsflow", "Standard_B1ms", VMCPU{Avg: 0.7, P95Hourly: 1.2, MaxHourly: 3.8, Max1m: 75.1}, "", skipSmallest},
		{"busy-sustained", "Standard_D8s_v5", VMCPU{Avg: 4.5, P95Hourly: 31, MaxHourly: 40, Max1m: 99}, "", skipPeakCPU},
		{"one-hot-hour", "Standard_D8s_v5", VMCPU{Avg: 1, P95Hourly: 2, MaxHourly: 55, Max1m: 99}, "", skipPeakCPU},
	}
	for _, c := range cases {
		f, why := azureVMFinding("s", "eastus", "rg", c.vm, c.size, c.cpu, 7)
		if f.Recommended != c.want || why != c.why {
			t.Errorf("%s (%s): got %q %q; want %q %q", c.vm, c.size, f.Recommended, why, c.want, c.why)
		}
		if why == "" && !strings.Contains(f.Utilization, "p95 hour") {
			t.Errorf("%s utilization %q", c.vm, f.Utilization)
		}
	}
}

func TestPercentile(t *testing.T) {
	v := make([]float64, 168)
	for i := range v {
		v[i] = float64(i + 1)
	}
	if got := percentile(v, 0.95); got != 160 {
		t.Fatalf("p95 of 1..168 = %v", got)
	}
	if percentile(nil, 0.95) != 0 || percentile([]float64{7}, 0.95) != 7 {
		t.Fatal("edge cases")
	}
}

func TestAzureLegacyPrices(t *testing.T) {
	ds12, ok := AzureVMHourlyPrice("Standard_DS12_v2")
	if !ok {
		t.Fatal("DS12_v2 not priced")
	}
	approx(t, "DS12_v2 uses its own price, not 12 vCPUs", ds12, 0.296)
	f, why := azureVMFinding("s", "eastus", "rg", "sandbox15-machine", "Standard_DS12_v2", VMCPU{Avg: 4.7, P95Hourly: 6.2, MaxHourly: 9.6, Max1m: 69.9}, 7)
	if why != "" || f.Recommended != "Standard_DS11_v2" {
		t.Fatalf("DS12_v2 finding: %q %+v", why, f)
	}
	approx(t, "DS12 -> DS11 saving", f.MonthlySavingsUSD, (0.296-0.148)*HoursPerMonth)
}

func TestAzurePrices(t *testing.T) {
	d4, _ := AzureVMHourlyPrice("Standard_D4s_v5")
	d8, _ := AzureVMHourlyPrice("Standard_D8s_v5")
	approx(t, "linear in vCPUs", d8, 2*d4)
	amd, _ := AzureVMHourlyPrice("Standard_D4as_v5")
	approx(t, "AMD discount", amd, d4*0.9)
	if _, ok := AzureVMHourlyPrice("Standard_NC6s_v3"); ok {
		t.Fatal("GPU series should not be priced")
	}
	ha, _ := AzureFlexHourlyPrice("Standard_D4ds_v5", "GeneralPurpose", true)
	single, _ := AzureFlexHourlyPrice("Standard_D4ds_v5", "GeneralPurpose", false)
	approx(t, "HA doubles", ha, 2*single)
	hs, _ := AzureSQLHourlyPrice("Hyperscale", 4, 1)
	approx(t, "hyperscale replica", hs, 2*4*azureSQLVCoreHour["Hyperscale"])
}

func TestAzureDiskCostRoundsUpToTier(t *testing.T) {
	approx(t, "P30 tier", AzureDiskMonthlyCost("Premium_LRS", 1000), 1024*0.132)
	approx(t, "small disk billed at 32GiB", AzureDiskMonthlyCost("Standard_LRS", 30), 32*0.04)
	approx(t, "v2 exact size", AzureDiskMonthlyCost("PremiumV2_LRS", 1000), 1000*0.0812)
}

func TestDownsizeAzureSQLVCores(t *testing.T) {
	for in, want := range map[int]int{8: 4, 6: 2, 32: 16, 40: 20, 80: 40} {
		if got, ok := DownsizeAzureSQLVCores(in); !ok || got != want {
			t.Errorf("DownsizeAzureSQLVCores(%d) = %d", in, got)
		}
	}
	if _, ok := DownsizeAzureSQLVCores(2); ok {
		t.Fatal("2 vCores is the floor")
	}
}

func TestAzureDBRules(t *testing.T) {
	base := azureDBCase{AzureDB: AzureDB{Subscription: "s", Region: "eastus", Group: "rg", Server: "srv"}, AvgCPU: 30, MaxCPU: 70, MaxConns: 50, HaveConns: true}

	pg := base
	pg.Kind, pg.SKU, pg.Tier, pg.MaxConns = AzurePostgresFlex, "Standard_D4ds_v5", "GeneralPurpose", 0
	f, ok := AzureDBFinding(pg, 10, 7)
	if !ok || f.Recommended != "stop server" || !strings.Contains(f.Reason, "after 7 days") || !strings.HasPrefix(f.Actions[0].Command, "az postgres flexible-server stop") {
		t.Fatalf("idle postgres: %+v", f)
	}

	my := base
	my.Kind, my.SKU, my.Tier, my.AvgCPU, my.MaxCPU = AzureMySQLFlex, "Standard_E8ds_v5", "MemoryOptimized", 3, 20
	f, ok = AzureDBFinding(my, 10, 7)
	if !ok || f.Recommended != "Standard_E4ds_v5" || !strings.Contains(f.Actions[0].Command, "--sku-name Standard_E4ds_v5 --tier MemoryOptimized") {
		t.Fatalf("low-cpu mysql: %+v", f)
	}
	approx(t, "mysql saving", f.MonthlySavingsUSD, 4*azureFlexVCoreHour["MemoryOptimized"]*HoursPerMonth)

	sql := base
	sql.Kind, sql.Name, sql.Tier, sql.VCores, sql.MaxConns = AzureSQLDatabase, "db", "GeneralPurpose", 4, 0
	f, ok = AzureDBFinding(sql, 10, 7)
	if !ok || !strings.Contains(f.Actions[0].Command, "--compute-model Serverless") || !strings.Contains(f.Actions[0].Command, "-s srv -n db") {
		t.Fatalf("idle sql: %+v", f)
	}

	bc := sql
	bc.Tier, bc.VCores, bc.MaxConns, bc.AvgCPU, bc.MaxCPU = "BusinessCritical", 8, 0, 2, 5
	f, ok = AzureDBFinding(bc, 10, 7)
	if !ok || f.Recommended != "BusinessCritical 4 vCores" {
		t.Fatalf("business critical cannot go serverless, should downsize: %+v", f)
	}

	if _, ok := AzureDBFinding(base, 10, 7); ok {
		t.Fatal("busy database flagged")
	}
	burst := base
	burst.Kind, burst.SKU, burst.Tier, burst.AvgCPU, burst.MaxCPU = AzurePostgresFlex, "Standard_B2s", "Burstable", 1, 5
	if _, ok := AzureDBFinding(burst, 10, 7); ok {
		t.Fatal("burstable servers are already the smallest class")
	}
}

func TestAzureDetect(t *testing.T) {
	for _, k := range []string{"AZURE_CLIENT_ID", "AZURE_TENANT_ID", "AZURE_CLIENT_SECRET", "AZURE_CLIENT_CERTIFICATE_PATH", "AZURE_FEDERATED_TOKEN_FILE"} {
		t.Setenv(k, "")
	}
	t.Setenv("AZURE_CONFIG_DIR", t.TempDir())
	s := NewAzureScanner(config.Default().Audit, nil)
	if ok, _ := s.Detect(); ok {
		t.Fatal("nothing configured")
	}
	t.Setenv("AZURE_CLIENT_ID", "id")
	t.Setenv("AZURE_TENANT_ID", "tenant")
	if ok, _ := s.Detect(); ok {
		t.Fatal("client id without a secret is not a credential")
	}
	t.Setenv("AZURE_CLIENT_SECRET", "secret")
	if ok, why := s.Detect(); !ok || why != "service principal" {
		t.Fatalf("service principal: %v %s", ok, why)
	}
	t.Setenv("AZURE_CLIENT_SECRET", "")
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "/var/run/secrets/token")
	if ok, why := s.Detect(); !ok || why != "workload identity" {
		t.Fatalf("workload identity: %v %s", ok, why)
	}
	t.Setenv("AZURE_FEDERATED_TOKEN_FILE", "")
	dir := t.TempDir()
	t.Setenv("AZURE_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "azureProfile.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if ok, why := s.Detect(); !ok || why != "az login" {
		t.Fatalf("az login: %v %s", ok, why)
	}
}

// --- end-to-end scan against a fake Azure Resource Manager -----------------

type fakeCred struct{}

func (fakeCred) GetToken(context.Context, policy.TokenRequestOptions) (azcore.AccessToken, error) {
	return azcore.AccessToken{Token: "fake", ExpiresOn: time.Now().Add(time.Hour)}, nil
}

const fakeSub = "00000000-0000-0000-0000-000000000001"

func fakeARM(t *testing.T) *httptest.Server {
	t.Helper()
	vmID := "/subscriptions/" + fakeSub + "/resourceGroups/rg-app/providers/Microsoft.Compute/virtualMachines/vm-idle"
	busyID := "/subscriptions/" + fakeSub + "/resourceGroups/rg-app/providers/Microsoft.Compute/virtualMachines/vm-busy"
	// A fixed number of days, not months: the golden file records the age in days.
	created := time.Now().AddDate(0, 0, -91).Format(time.RFC3339)
	vmBase := "/subscriptions/" + fakeSub + "/resourceGroups/rg-app/providers/Microsoft.Compute/virtualMachines/"
	accountID := func(name string) string {
		return "/subscriptions/" + fakeSub + "/resourceGroups/rg-data/providers/Microsoft.Storage/storageAccounts/" + name
	}
	vm := func(id, name string, size ...string) map[string]any {
		sz := "Standard_D8s_v5"
		if len(size) > 0 {
			sz = size[0]
		}
		return map[string]any{"id": id, "name": name, "location": "eastus", "properties": map[string]any{
			"timeCreated": created, "hardwareProfile": map[string]any{"vmSize": sz}}}
	}
	status := func(id string, state ...string) map[string]any {
		st := "running"
		if len(state) > 0 {
			st = state[0]
		}
		return map[string]any{"id": id, "properties": map[string]any{"instanceView": map[string]any{
			"statuses": []any{map[string]any{"code": "ProvisioningState/succeeded"}, map[string]any{"code": "PowerState/" + st}}}}}
	}
	series := func(avg, mx float64) []any {
		var data []any
		for i := 0; i < 7*24; i++ {
			data = append(data, map[string]any{"timeStamp": time.Now().Add(-time.Duration(i) * time.Hour).UTC().Format(time.RFC3339), "average": avg, "maximum": mx})
		}
		return []any{map[string]any{"data": data}}
	}
	return httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake" {
			http.Error(w, "no token", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("scanner made a non-read request: %s %s", r.Method, r.URL.Path)
		}
		p := r.URL.Path
		var body any
		switch {
		case strings.HasSuffix(p, "/blobServices/default/providers/Microsoft.Insights/metrics"):
			var data []any
			for i := 0; i < 24; i++ {
				data = append(data, map[string]any{"timeStamp": time.Now().Add(-time.Duration(i) * time.Hour).UTC().Format(time.RFC3339), "average": 5.0 * (1 << 30)})
			}
			body = map[string]any{"value": []any{map[string]any{"name": map[string]any{"value": "BlobCapacity"}, "timeseries": []any{map[string]any{"data": data}}}}}
		case strings.HasSuffix(p, "/providers/Microsoft.Storage/storageAccounts"):
			if r.URL.Query().Get("api-version") == "" {
				t.Errorf("no api-version: %s", r.URL)
			}
			if r.URL.Query().Get("page") == "" { // the first page links to the second
				body = map[string]any{"value": []any{map[string]any{"id": accountID("stdata"), "name": "stdata", "location": "eastus", "kind": "StorageV2",
					"tags": map[string]any{"team": "data"}}},
					"nextLink": "https://" + r.Host + p + "?api-version=2023-05-01&page=2"}
			} else {
				body = map[string]any{"value": []any{map[string]any{"id": accountID("stfiles"), "name": "stfiles", "location": "eastus", "kind": "FileStorage"}}}
			}
		case strings.HasSuffix(p, "/storageAccounts/stdata/blobServices/default/containers"):
			c := func(name, access string, deleted bool) map[string]any {
				return map[string]any{"id": accountID("stdata") + "/blobServices/default/containers/" + name, "name": name,
					"properties": map[string]any{"publicAccess": access, "lastModifiedTime": time.Now().AddDate(0, 0, -40).Format(time.RFC3339), "deleted": deleted}}
			}
			body = map[string]any{"value": []any{c("raw", "None", false), c("public-assets", "Blob", false), c("gone", "None", true)}}
		case strings.Contains(p, "/storageAccounts/stfiles/"):
			t.Errorf("listed blob containers of a FileStorage account: %s", p)
			http.Error(w, "", http.StatusBadRequest)
			return
		case strings.HasSuffix(p, "/providers/Microsoft.Insights/metrics"):
			avg, mx := 2.0, 99.0 // idle, with the one-minute spikes every real VM has
			if strings.Contains(p, "vm-busy") {
				avg, mx = 45, 90
			}
			body = map[string]any{"value": []any{map[string]any{"name": map[string]any{"value": "Percentage CPU"}, "timeseries": series(avg, mx)}}}
		case strings.HasSuffix(p, "/providers/Microsoft.Compute/virtualMachines") && r.URL.Query().Get("statusOnly") == "true":
			body = map[string]any{"value": []any{status(vmID), status(busyID), status(vmBase+"vm-stopped", "deallocated"),
				status(vmBase + "vm-legacy"), status(vmBase + "vm-netbird")}}
		case strings.HasSuffix(p, "/providers/Microsoft.Compute/virtualMachines"):
			body = map[string]any{"value": []any{vm(vmID, "vm-idle"), vm(busyID, "vm-busy"), vm(vmBase+"vm-stopped", "vm-stopped", "Standard_D4s_v3"),
				vm(vmBase+"vm-legacy", "vm-legacy", "Standard_DS12_v2"), vm(vmBase+"vm-netbird", "vm-netbird", "Standard_B2als_v2")}}
		case strings.HasSuffix(p, "/providers/Microsoft.Compute/disks"):
			body = map[string]any{"value": []any{
				map[string]any{"id": "/subscriptions/" + fakeSub + "/resourceGroups/rg-app/providers/Microsoft.Compute/disks/orphan", "name": "orphan", "location": "eastus",
					"sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{"diskState": "Unattached", "diskSizeGB": 256, "timeCreated": created}},
				map[string]any{"id": "/subscriptions/" + fakeSub + "/resourceGroups/rg-app/providers/Microsoft.Compute/disks/os", "name": "os", "location": "eastus",
					"managedBy": vmID, "sku": map[string]any{"name": "Premium_LRS"}, "properties": map[string]any{"diskState": "Attached", "diskSizeGB": 128}},
			}}
		case strings.Contains(p, "/providers/Microsoft.DBforPostgreSQL/"), strings.Contains(p, "/providers/Microsoft.DBforMySQL/"), strings.Contains(p, "/providers/Microsoft.Sql/"):
			body = map[string]any{"value": []any{}}
		default:
			http.Error(w, fmt.Sprintf(`{"error":{"code":"NotFound","message":"%s"}}`, p), http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(body)
	}))
}

// azureFixture returns a scanner that talks only to srv.
func azureFixture(srv *httptest.Server) *AzureScanner {
	a := config.Default().Audit
	a.Azure.Subscriptions = []string{fakeSub}
	s := NewAzureScanner(a, nil)
	s.cred = fakeCred{}
	s.opts = &arm.ClientOptions{ClientOptions: policy.ClientOptions{
		Transport: srv.Client(),
		Cloud: cloud.Configuration{Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
			cloud.ResourceManager: {Endpoint: srv.URL, Audience: "https://management.azure.com"},
		}},
		Retry: policy.RetryOptions{MaxRetries: -1},
	}}
	return s
}

func TestAzureScanEndToEnd(t *testing.T) {
	srv := fakeARM(t)
	defer srv.Close()
	a := config.Default().Audit
	a.Azure.Subscriptions = []string{fakeSub}
	var logs bytes.Buffer
	s := NewAzureScanner(a, slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s.cred = fakeCred{}
	s.opts = &arm.ClientOptions{ClientOptions: policy.ClientOptions{
		Transport: srv.Client(),
		Cloud: cloud.Configuration{Services: map[cloud.ServiceName]cloud.ServiceConfiguration{
			cloud.ResourceManager: {Endpoint: srv.URL, Audience: "https://management.azure.com"},
		}},
		Retry: policy.RetryOptions{MaxRetries: -1},
	}}
	findings, err := s.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]WasteFinding{}
	for _, f := range findings {
		got[f.ID] = f
	}
	if len(got) != 3 {
		t.Fatalf("want 2 idle VMs + orphaned disk, got %v", findings)
	}
	if f := got["azure/vm/rg-app/vm-legacy"]; f.Recommended != "Standard_DS11_v2" {
		t.Fatalf("legacy DS12_v2 VM: %+v", f)
	}
	out := logs.String()
	for vm, reason := range map[string]string{
		"vm-stopped": "not running",
		"vm-busy":    "average CPU at or above vm_idle_cpu_percent",
		"vm-netbird": skipSmallest,
	} {
		if !strings.Contains(out, "vm="+vm) || !strings.Contains(out, reason) {
			t.Errorf("no skip log for %s (%s) in:\n%s", vm, reason, out)
		}
	}
	if !strings.Contains(out, "power_state=deallocated") || !strings.Contains(out, "vms=5 flagged=2") {
		t.Errorf("missing power state or summary in:\n%s", out)
	}
	vm, ok := got["azure/vm/rg-app/vm-idle"]
	if !ok || vm.Recommended != "Standard_D4s_v5" || vm.Account != fakeSub || !strings.Contains(vm.Actions[0].Command, "az vm resize --subscription "+fakeSub+" -g rg-app -n vm-idle --size Standard_D4s_v5") {
		t.Fatalf("vm finding: %+v", vm)
	}
	disk, ok := got["azure/disk/rg-app/orphan"]
	if !ok || !disk.Actions[0].Destructive {
		t.Fatalf("disk finding: %+v", disk)
	}
	approx(t, "disk cost", disk.MonthlySavingsUSD, 256*0.132)
}

// Every disk is listed, attached or not, and blob containers come with
// their account's size; only the unattached disk is a finding.
func TestAzureListsAllDisksAndBlobContainers(t *testing.T) {
	srv := fakeARM(t)
	defer srv.Close()
	s := azureFixture(srv)
	inv, err := s.Discover(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Metrics(t.Context(), inv.Resources); err != nil {
		t.Fatal(err)
	}
	byName := map[string]*Resource{}
	for _, r := range inv.Resources {
		byName[r.Name] = r
	}
	os, orphan := byName["os"], byName["orphan"]
	if os == nil || orphan == nil {
		t.Fatalf("want both disks, got %v", inv.Resources)
	}
	if !os.Volume.Attached || os.Volume.Idle != "attached to vm-idle" || os.Metrics["attached"] != 1 || os.Metrics["size_gib"] != 128 || os.MonthlyCostUSD == 0 {
		t.Errorf("attached disk: %+v %+v", os, os.Volume)
	}
	if orphan.Volume.Attached || orphan.Metrics["attached"] != 0 {
		t.Errorf("unattached disk marked attached")
	}
	var blobs []string
	for _, r := range inv.Resources {
		if r.Kind == KindBlobContainer {
			blobs = append(blobs, r.Name)
		}
	}
	if strings.Join(blobs, ",") != "stdata/public-assets,stdata/raw" && strings.Join(blobs, ",") != "stdata/raw,stdata/public-assets" {
		t.Fatalf("blob containers: %v", blobs)
	}
	raw, pub := byName["stdata/raw"], byName["stdata/public-assets"]
	if raw.Metrics["public_access"] != 0 || pub.Metrics["public_access"] != 1 {
		t.Errorf("public access: raw %v, public-assets %v", raw.Metrics, pub.Metrics)
	}
	if raw.Metrics["days_since_modified"] != 40 || raw.Metrics["account_blob_gib"] != 5 || raw.Tags["team"] != "data" || raw.Team != "data" {
		t.Errorf("raw container: %+v", raw)
	}
	if !slices.ContainsFunc(inv.Scopes, func(sc Scope) bool { return sc.Covers(KindBlobContainer, fakeSub, "eastus") }) {
		t.Errorf("blob containers are not marked as completely listed: %+v", inv.Scopes)
	}
}
