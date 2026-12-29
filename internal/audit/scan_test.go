package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"text/template"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	cwtypes "github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/aws/aws-sdk-go-v2/service/ec2"
	"github.com/aws/aws-sdk-go-v2/service/rds"
	"github.com/digitalocean/godo"
	compute "google.golang.org/api/compute/v1"
	monitoring "google.golang.org/api/monitoring/v3"
	"google.golang.org/api/option"
	sqladmin "google.golang.org/api/sqladmin/v1"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	metricsv1beta1 "k8s.io/metrics/pkg/apis/metrics/v1beta1"
	metricsfake "k8s.io/metrics/pkg/client/clientset/versioned/fake"

	"github.com/torqbit/torqbit/internal/config"
)

// These tests run the scanners against fixtures in testdata/ and compare the
// findings with files recorded before collection and rules were separated.

var update = flag.Bool("update", false, "rewrite golden files")

// fixture reads a testdata file, expanding {{daysAgo N}} to a timestamp.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	tpl := template.Must(template.New(name).Funcs(template.FuncMap{"daysAgo": func(n int) string {
		return time.Now().UTC().Add(-time.Duration(n*24+1) * time.Hour).Format(time.RFC3339)
	}}).Parse(string(raw)))
	var b bytes.Buffer
	if err := tpl.Execute(&b, nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

type fakeSeries struct {
	Avg, Max float64
	Points   int
	OneHour  float64 `json:"one_hour"` // a single busy hour
}

func (f fakeSeries) hourly() []float64 {
	v := make([]float64, f.Points)
	for i := range v {
		v[i] = f.Avg
	}
	if f.OneHour > 0 {
		v[0] = f.OneHour
	}
	return v
}

func metricFixture(t *testing.T, name string) map[string]fakeSeries {
	t.Helper()
	out := map[string]fakeSeries{}
	if err := json.Unmarshal(fixture(t, name), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var snapshotDate = regexp.MustCompile(`torqbit-final-\d{8}`)

func checkGolden(t *testing.T, name string, findings []WasteFinding) {
	t.Helper()
	sort.Slice(findings, func(i, j int) bool { return findings[i].ID < findings[j].ID })
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	if err := enc.Encode(findings); err != nil {
		t.Fatal(err)
	}
	got := snapshotDate.ReplaceAll(b.Bytes(), []byte("torqbit-final-DATE"))
	path := filepath.Join("testdata", "golden", name+".json")
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("findings differ from %s:\n%s", path, got)
	}
}

// --- AWS ---------------------------------------------------------------------

type fakeCloudWatch map[string]fakeSeries

func (f fakeCloudWatch) GetMetricData(_ context.Context, in *cloudwatch.GetMetricDataInput, _ ...func(*cloudwatch.Options)) (*cloudwatch.GetMetricDataOutput, error) {
	out := &cloudwatch.GetMetricDataOutput{}
	for _, q := range in.MetricDataQueries {
		m := q.MetricStat.Metric
		s, ok := f[aws.ToString(m.MetricName)+"/"+aws.ToString(m.Dimensions[0].Value)]
		if !ok {
			continue
		}
		v := s.hourly()
		if aws.ToString(q.MetricStat.Stat) == "Maximum" {
			v = []float64{s.Max}
		}
		out.MetricDataResults = append(out.MetricDataResults, cwtypes.MetricDataResult{Id: q.Id, Values: v})
	}
	return out, nil
}

// awsFixture serves testdata/aws and returns a scanner that talks only to it.
func awsFixture(t *testing.T) *AWSScanner {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		action := r.Form.Get("Action")
		if !strings.HasPrefix(action, "Describe") && !strings.HasPrefix(action, "Get") {
			t.Errorf("scanner made a non-read request: %s", action)
		}
		w.Header().Set("Content-Type", "text/xml")
		_, _ = w.Write(fixture(t, "aws/"+action+".xml"))
	}))
	t.Cleanup(srv.Close)
	for k, v := range map[string]string{"HOME": t.TempDir(), "AWS_PROFILE": "", "AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test",
		"AWS_REGION": "us-east-1", "AWS_EC2_METADATA_DISABLED": "true", "AWS_ENDPOINT_URL": srv.URL} {
		t.Setenv(k, v)
	}
	base, err := awsconfig.LoadDefaultConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	s := NewAWSScanner(config.Default().Audit, nil)
	cw := fakeCloudWatch(metricFixture(t, "aws/metrics.json"))
	s.newClients = func(region string) (ec2API, rdsAPI, cloudwatchAPI) {
		c := base.Copy()
		c.Region = region
		return ec2.NewFromConfig(c), rds.NewFromConfig(c), cw
	}
	return s
}

func TestAWSScanFixtures(t *testing.T) {
	f, err := awsFixture(t).Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "aws", f)
}

// --- GCP ---------------------------------------------------------------------

func gcpServer(t *testing.T) *httptest.Server {
	t.Helper()
	metrics := metricFixture(t, "gcp/metrics.json")
	metricType := regexp.MustCompile(`metric\.type="[a-z]+\.googleapis\.com/([^"]+)"`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("scanner made a non-read request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/aggregated/instances"):
			_, _ = w.Write(fixture(t, "gcp/instances.json"))
		case strings.HasSuffix(p, "/aggregated/disks"):
			_, _ = w.Write(fixture(t, "gcp/disks.json"))
		case strings.HasSuffix(p, "/timeSeries"):
			q := r.URL.Query()
			name := metricType.FindStringSubmatch(q.Get("filter"))[1]
			label := "instance_id"
			if strings.HasPrefix(name, "database/") {
				label = "database_id"
			}
			name = strings.TrimPrefix(strings.TrimPrefix(name, "database/postgresql/"), "database/network/")
			var series []any
			for k, s := range metrics {
				i := strings.LastIndex(k, "/")
				if !strings.HasSuffix(k[:i], name) || strings.HasPrefix(k, "database/") != (name == "database/cpu/utilization") && strings.HasSuffix(name, "cpu/utilization") {
					continue
				}
				vals := s.hourly()
				if q.Get("aggregation.perSeriesAligner") == "ALIGN_MAX" {
					vals = []float64{s.Max}
				}
				var pts []any
				for _, v := range vals {
					pts = append(pts, map[string]any{"value": map[string]any{"doubleValue": v}})
				}
				series = append(series, map[string]any{"resource": map[string]any{"labels": map[string]string{label: k[i+1:]}}, "points": pts})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"timeSeries": series})
		case strings.HasSuffix(p, "/instances"):
			_, _ = w.Write(fixture(t, "gcp/sql.json"))
		default:
			t.Errorf("unexpected request %s", p)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestGCPScanFixtures(t *testing.T) {
	srv := gcpServer(t)
	opts := []option.ClientOption{option.WithEndpoint(srv.URL + "/"), option.WithHTTPClient(srv.Client())}
	cs, err := compute.NewService(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := monitoring.NewService(t.Context(), opts...)
	ss, _ := sqladmin.NewService(t.Context(), opts...)
	s := NewGCPScanner(config.Default().Audit, nil)
	s.connect = func(context.Context) (*gcpServices, error) { return &gcpServices{[]string{"proj"}, cs, ms, ss}, nil }
	f, err := s.Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "gcp", f)
}

// --- DigitalOcean --------------------------------------------------------------

func doServer(t *testing.T) (*godo.Client, *http.Client) {
	t.Helper()
	db := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "metrics" || p != "pw" {
			http.Error(w, "auth", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write(fixture(t, "do/dbmetrics.txt"))
	}))
	t.Cleanup(db.Close)
	dbURL, _ := url.Parse(db.URL)
	util := map[string]float64{"1": 0.03125, "2": 0.03125, "3": 0.5}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("scanner made a non-read request: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		switch p := strings.TrimPrefix(r.URL.Path, "/v2/"); p {
		case "droplets", "sizes", "volumes":
			_, _ = w.Write(fixture(t, "do/"+p+".json"))
		case "databases":
			b := bytes.ReplaceAll(fixture(t, "do/databases.json"), []byte("DBHOST"), []byte(dbURL.Hostname()))
			_, _ = w.Write(bytes.ReplaceAll(b, []byte("65535"), []byte(dbURL.Port())))
		case "databases/metrics/credentials":
			_, _ = w.Write([]byte(`{"credentials":{"basic_auth_username":"metrics","basic_auth_password":"pw"}}`))
		case "account":
			_, _ = w.Write([]byte(`{"account":{"team":{"name":"acme","uuid":"u"}}}`))
		case "monitoring/metrics/droplet/cpu":
			u := util[r.URL.Query().Get("host_id")]
			end := time.Now().Truncate(time.Hour).Unix()
			var idle, user []any
			for i := int64(0); i <= 168; i++ {
				ts := end - (168-i)*3600
				idle = append(idle, []any{ts, fmt.Sprint(float64(i) * 3600 * (1 - u))})
				user = append(user, []any{ts, fmt.Sprint(float64(i) * 3600 * u)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "data": map[string]any{"resultType": "matrix", "result": []any{
				map[string]any{"metric": map[string]string{"mode": "idle"}, "values": idle},
				map[string]any{"metric": map[string]string{"mode": "user"}, "values": user}}}})
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	c, err := godo.New(srv.Client(), godo.SetBaseURL(srv.URL+"/"))
	if err != nil {
		t.Fatal(err)
	}
	return c, db.Client()
}

func TestDOScanFixtures(t *testing.T) {
	c, dbHTTP := doServer(t)
	checkGolden(t, "do", scanDOFixture(t, c, dbHTTP))
}

func scanDOFixture(t *testing.T, c *godo.Client, dbHTTP *http.Client) []WasteFinding {
	t.Helper()
	a := config.Default().Audit
	a.DigitalOcean.Token = "test"
	s := NewDOScanner(a, nil)
	s.http, s.client = dbHTTP, c
	out, err := s.Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// --- Kubernetes ------------------------------------------------------------------

func k8sItems[T any](t *testing.T, name string) []T {
	t.Helper()
	var l struct{ Items []T }
	if err := json.Unmarshal(fixture(t, "k8s/"+name+".json"), &l); err != nil {
		t.Fatal(err)
	}
	return l.Items
}

func k8sFixture(t *testing.T, cfg config.K8sAuditConfig) *K8sScanner {
	t.Helper()
	var objs []runtime.Object
	for _, o := range k8sItems[corev1.Pod](t, "pods") {
		objs = append(objs, &o)
	}
	for _, o := range k8sItems[appsv1.ReplicaSet](t, "replicasets") {
		objs = append(objs, &o)
	}
	for _, o := range k8sItems[autoscalingv2.HorizontalPodAutoscaler](t, "hpas") {
		objs = append(objs, &o)
	}
	for _, o := range k8sItems[corev1.Node](t, "nodes") {
		objs = append(objs, &o)
	}
	client := k8sfake.NewClientset(objs...)
	mc := metricsfake.NewSimpleClientset()
	mc.PrependReactor("list", "pods", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.PodMetricsList{Items: k8sItems[metricsv1beta1.PodMetrics](t, "podmetrics")}, nil
	})
	mc.PrependReactor("list", "nodes", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &metricsv1beta1.NodeMetricsList{Items: k8sItems[metricsv1beta1.NodeMetrics](t, "nodemetrics")}, nil
	})
	t.Cleanup(func() {
		for _, a := range append(client.Actions(), mc.Actions()...) {
			if a.GetVerb() != "list" && a.GetVerb() != "get" {
				t.Errorf("scanner made a non-read request: %s %s", a.GetVerb(), a.GetResource().Resource)
			}
		}
	})
	s := NewK8sScanner(cfg, nil)
	s.initOnce.Do(func() { s.client, s.metrics, s.cluster = client, mc, "test-cluster" })
	return s
}

func TestK8sScanFixtures(t *testing.T) {
	f, err := k8sFixture(t, config.Default().Audit.Kubernetes).Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "k8s", f)
}

func TestAzureScanFixtures(t *testing.T) {
	srv := fakeARM(t)
	defer srv.Close()
	s := azureFixture(srv)
	f, err := s.Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "azure", f)
}
