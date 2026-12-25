package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		{"Standard_D2s_v5", 1, "", false}, // floor
		{"Standard_B2ms", 1, "Standard_B1ms", true},
		{"Standard_D48s_v5", 1, "", false},  // not a power of two
		{"Standard_E8-4s_v5", 1, "", false}, // constrained vCPU
		{"Standard_D4ds_v4", 1, "Standard_D2ds_v4", true},
	}
	for _, c := range cases {
		got, ok := DownsizeAzureSize(c.in, c.steps)
		if got != c.want || ok != c.ok {
			t.Errorf("DownsizeAzureSize(%s, %d) = %q, %v", c.in, c.steps, got, ok)
		}
	}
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
	base := AzureDB{Subscription: "s", Region: "eastus", Group: "rg", Server: "srv", AvgCPU: 30, MaxCPU: 70, MaxConns: 50, HaveConns: true}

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
	created := time.Now().AddDate(0, -3, 0).Format(time.RFC3339)
	vm := func(id, name string) map[string]any {
		return map[string]any{"id": id, "name": name, "location": "eastus", "properties": map[string]any{
			"timeCreated": created, "hardwareProfile": map[string]any{"vmSize": "Standard_D8s_v5"}}}
	}
	status := func(id string) map[string]any {
		return map[string]any{"id": id, "properties": map[string]any{"instanceView": map[string]any{
			"statuses": []any{map[string]any{"code": "ProvisioningState/succeeded"}, map[string]any{"code": "PowerState/running"}}}}}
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
		case strings.HasSuffix(p, "/providers/Microsoft.Insights/metrics"):
			avg, mx := 2.0, 12.0
			if strings.Contains(p, "vm-busy") {
				avg, mx = 45, 90
			}
			body = map[string]any{"value": []any{map[string]any{"name": map[string]any{"value": "Percentage CPU"}, "timeseries": series(avg, mx)}}}
		case strings.HasSuffix(p, "/providers/Microsoft.Compute/virtualMachines") && r.URL.Query().Get("statusOnly") == "true":
			body = map[string]any{"value": []any{status(vmID), status(busyID)}}
		case strings.HasSuffix(p, "/providers/Microsoft.Compute/virtualMachines"):
			body = map[string]any{"value": []any{vm(vmID, "vm-idle"), vm(busyID, "vm-busy")}}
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

func TestAzureScanEndToEnd(t *testing.T) {
	srv := fakeARM(t)
	defer srv.Close()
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
	findings, err := s.Scan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]WasteFinding{}
	for _, f := range findings {
		got[f.ID] = f
	}
	if len(got) != 2 {
		t.Fatalf("want idle VM + orphaned disk, got %v", findings)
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
