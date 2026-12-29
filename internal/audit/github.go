package audit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/torqbit/torqbit/internal/config"
	"github.com/torqbit/torqbit/internal/rules"
)

const (
	githubDays = 14
	// githubMaxRuns limits the API requests: one per run, and a token may
	// send 5,000 an hour.
	githubMaxRuns  = 300
	githubParallel = 4
)

// GitHubCollector reads GitHub Actions runs and jobs.
type GitHubCollector struct {
	cfg    config.GitHubAuditConfig
	client *restClient
	log    *slog.Logger
	now    func() time.Time
}

// NewGitHubCollector builds a GitHub Actions collector.
func NewGitHubCollector(a config.AuditConfig, log *slog.Logger) *GitHubCollector {
	if log == nil {
		log = slog.Default()
	}
	c := newRESTClient(firstNonEmpty(a.GitHub.URL, "https://api.github.com"), a.GitHub.Token)
	c.accept = "application/vnd.github+json"
	return &GitHubCollector{cfg: a.GitHub, client: c, log: log, now: time.Now}
}

// Name implements Collector.
func (s *GitHubCollector) Name() Provider { return ProviderGitHub }

// Detect implements Collector.
func (s *GitHubCollector) Detect() (bool, string) {
	switch {
	case len(s.cfg.Repositories) == 0:
		return false, "audit.github.repositories not set"
	case s.cfg.Token == "":
		return false, "GITHUB_TOKEN not set"
	}
	return true, "audit.github"
}

type githubRun struct {
	ID        int64     `json:"id"`
	Path      string    `json:"path"` // .github/workflows/ci.yml
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"created_at"`
}

type githubJob struct {
	Name        string    `json:"name"`
	Attempt     int       `json:"run_attempt"`
	Conclusion  string    `json:"conclusion"`
	StartedAt   time.Time `json:"started_at"`
	CompletedAt time.Time `json:"completed_at"`
	Labels      []string  `json:"labels"`
}

func (j githubJob) failed() bool { return j.Conclusion == "failure" || j.Conclusion == "timed_out" }

// minutes is what GitHub bills: every started minute.
func (j githubJob) minutes() float64 {
	if d := j.CompletedAt.Sub(j.StartedAt); d > 0 {
		return math.Ceil(d.Minutes())
	}
	return 0
}

// CIJobSpec describes a CI job.
type CIJobSpec struct {
	Host       string // of GitHub Enterprise; empty = github.com
	Repository string
	Workflow   string
	// The latest failure that passed when it was run again.
	FlakyRun     int64
	FlakyAttempt int
	WastedUSD    float64 // a month
}

// Discover implements Collector.
func (s *GitHubCollector) Discover(ctx context.Context) (*Inventory, error) {
	if ok, why := s.Detect(); !ok {
		return nil, fmt.Errorf("%w: %s", ErrNotConfigured, why)
	}
	inv := &Inventory{}
	var errs []error
	for _, repo := range s.cfg.Repositories {
		rs, err := s.repository(ctx, repo)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", repo, err))
			continue
		}
		inv.add(Scope{Account: repo, Kind: KindCIJob}, rs)
	}
	return inv, errors.Join(errs...)
}

// Metrics implements Collector; discovery already reads the numbers.
func (s *GitHubCollector) Metrics(context.Context, []*Resource) error { return nil }

func (s *GitHubCollector) repository(ctx context.Context, repo string) ([]*Resource, error) {
	var info struct {
		Private bool `json:"private"`
	}
	if err := s.client.getJSON(ctx, "/repos/"+repo, nil, &info); err != nil {
		return nil, err
	}
	since := s.now().UTC().AddDate(0, 0, -githubDays)
	runs, err := s.runs(ctx, repo, since)
	if err != nil {
		return nil, err
	}
	if len(runs) == githubMaxRuns {
		since = runs[len(runs)-1].CreatedAt // newest first
		s.log.Info("only the newest workflow runs are read", "repository", repo, "runs", githubMaxRuns, "since", since)
	}

	jobs := make([][]githubJob, len(runs))
	errs := make([]error, len(runs))
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	limit := make(chan struct{}, githubParallel)
	var wg sync.WaitGroup
	for i, run := range runs {
		wg.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			if jobs[i], errs[i] = s.jobs(ctx, repo, run.ID); errs[i] != nil {
				cancel()
			}
		})
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil && !errors.Is(err, context.Canceled) {
			return nil, err
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	host := s.enterpriseHost()
	// GitHub Enterprise Server has only self-hosted runners.
	billed := info.Private && (host == "" || strings.HasSuffix(host, ".ghe.com"))
	out := ciJobs(repo, billed, runs, jobs, s.now().Sub(since))
	for _, r := range out {
		r.CIJob.Host = host
	}
	return out, nil
}

func (s *GitHubCollector) enterpriseHost() string {
	u, err := url.Parse(s.client.base)
	if err != nil || u.Host == "api.github.com" {
		return ""
	}
	return strings.TrimPrefix(u.Host, "api.") // api.acme.ghe.com or ghe.acme.com/api/v3
}

func (s *GitHubCollector) runs(ctx context.Context, repo string, since time.Time) ([]githubRun, error) {
	var out []githubRun
	for page := 1; ; page++ {
		var res struct {
			Runs []githubRun `json:"workflow_runs"`
		}
		if err := s.client.getJSON(ctx, "/repos/"+repo+"/actions/runs", url.Values{"status": {"completed"}, "created": {">=" + since.Format(time.DateOnly)},
			"per_page": {"100"}, "page": {strconv.Itoa(page)}}, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Runs...)
		if len(out) >= githubMaxRuns {
			return out[:githubMaxRuns], nil
		}
		if len(res.Runs) < 100 {
			return out, nil
		}
	}
}

// jobs lists the jobs of every attempt of a run.
func (s *GitHubCollector) jobs(ctx context.Context, repo string, run int64) ([]githubJob, error) {
	var out []githubJob
	for page := 1; ; page++ {
		var res struct {
			Jobs []githubJob `json:"jobs"`
		}
		if err := s.client.getJSON(ctx, fmt.Sprintf("/repos/%s/actions/runs/%d/jobs", repo, run), url.Values{"filter": {"all"}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}, &res); err != nil {
			return nil, err
		}
		out = append(out, res.Jobs...)
		if len(res.Jobs) < 100 {
			return out, nil
		}
	}
}

// ciJobs adds up runs per job. A job is flaky in a run if it failed and then
// passed when the same run, so the same commit, was run again.
func ciJobs(repo string, private bool, runs []githubRun, jobs [][]githubJob, window time.Duration) []*Resource {
	type stats struct {
		spec                                         CIJobSpec
		name, workflow                               string
		executions, failures, flaky, minutes, wasted float64
		cost                                         float64
	}
	byID := map[string]*stats{}
	for i, run := range runs {
		byName := map[string][]githubJob{}
		for _, j := range jobs[i] {
			// Later attempts repeat jobs that were not run again.
			copied := slices.ContainsFunc(byName[j.Name], func(o githubJob) bool { return o.StartedAt.Equal(j.StartedAt) })
			if !copied && (j.failed() || j.Conclusion == "success") { // not skipped or cancelled
				byName[j.Name] = append(byName[j.Name], j)
			}
		}
		for name, js := range byName {
			id := run.Path + "/" + name
			st := byID[id]
			if st == nil {
				st = &stats{name: name, workflow: run.Name}
				byID[id] = st
			}
			slices.SortFunc(js, func(a, b githubJob) int { return a.Attempt - b.Attempt })
			flaky := false
			for n, j := range js {
				price := runnerPrice(private, j.Labels)
				st.executions++
				st.minutes += j.minutes()
				st.cost += j.minutes() * price
				if !j.failed() {
					continue
				}
				st.failures++
				if !slices.ContainsFunc(js[n+1:], func(o githubJob) bool { return !o.failed() }) {
					continue
				}
				flaky = true
				st.wasted += j.minutes()
				st.spec.WastedUSD += j.minutes() * price
				if run.ID > st.spec.FlakyRun || run.ID == st.spec.FlakyRun && j.Attempt > st.spec.FlakyAttempt {
					st.spec.FlakyRun, st.spec.FlakyAttempt = run.ID, j.Attempt
				}
			}
			if flaky {
				st.flaky++
			}
		}
	}
	scale := HoursPerMonth / max(window.Hours(), 24)
	var out []*Resource
	for _, id := range sortedKeys(byID) {
		st := byID[id]
		st.spec.Repository, st.spec.Workflow = repo, st.workflow
		st.spec.WastedUSD *= scale
		out = append(out, ciJob(id, st.name, st.spec, st.cost*scale, map[string]float64{"job_runs": st.executions, "job_failures": st.failures,
			"flaky_runs": st.flaky, "job_minutes": st.minutes, "wasted_minutes": st.wasted}))
	}
	return out
}

func ciJob(id, name string, spec CIJobSpec, monthly float64, metrics map[string]float64) *Resource {
	return &Resource{Kind: KindCIJob, Provider: ProviderGitHub, Account: spec.Repository, Type: "GitHubActionsJob", ID: id, Name: name,
		findingID: "github/" + spec.Repository + "/" + id, displayName: spec.Repository + " " + name, MonthlyCostUSD: monthly, Metrics: metrics, CIJob: &spec}
}

// runnerPrice is the price per minute of GitHub's standard runners, which are
// free in public repositories. It is 0 for self-hosted runners and for larger
// ones, whose labels are chosen by each organization.
// https://docs.github.com/billing/reference/actions-runner-pricing
func runnerPrice(private bool, labels []string) float64 {
	if !private || slices.Contains(labels, "self-hosted") {
		return 0
	}
	for _, l := range labels {
		os, version, _ := strings.Cut(strings.ToLower(l), "-")
		version, arm := strings.CutSuffix(version, "-arm")
		if version != "latest" && version != "slim" && strings.Trim(version, "0123456789.") != "" {
			continue
		}
		switch {
		case os == "ubuntu" && version == "slim":
			return 0.002
		case os == "ubuntu" && arm:
			return 0.005
		case os == "ubuntu" && version != "":
			return 0.006
		case os == "windows" && version != "":
			return 0.010
		case os == "macos" && version != "":
			return 0.062
		}
	}
	return 0
}

// --- CI-01 flaky jobs --------------------------------------------------------

func evalFlakyJobs(e *Engine, rule *rules.Rule, rs []*Resource) []WasteFinding {
	var out []WasteFinding
	for _, r := range rs {
		flaky, j := r.Metrics["flaky_runs"], r.CIJob
		if r.NoData || flaky < rule.Param("min_flaky_runs") {
			continue
		}
		f := newFinding(r, CategoryCIFlaky)
		f.Advisory = true
		f.Current, f.Recommended = fmt.Sprintf("flaky in %.0f runs", flaky), "fix or quarantine the test"
		f.Utilization = fmt.Sprintf("%.0f of %.0f job runs failed", r.Metrics["job_failures"], r.Metrics["job_runs"])
		f.Reason = fmt.Sprintf("In %.0f workflow runs this job failed and then passed on the same commit when it was run again. The failed attempts used %.0f minutes, and people learn to ignore a red build.",
			flaky, r.Metrics["wasted_minutes"])
		f.MonthlyCostUSD, f.MonthlySavingsUSD = r.MonthlyCostUSD, j.WastedUSD
		f.Actions = e.fix(rule, "logs", map[string]string{"repository": strings.TrimPrefix(j.Host+"/"+j.Repository, "/"), "workflow": j.Workflow, "job": r.Name,
			"run": strconv.FormatInt(j.FlakyRun, 10), "attempt": strconv.Itoa(j.FlakyAttempt)})
		out = append(out, f)
	}
	return out
}
