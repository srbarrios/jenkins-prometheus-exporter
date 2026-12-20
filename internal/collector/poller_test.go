package collector

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"

	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

const testConfig = `
jenkins: {url: "%URL%", user: bot, token: tok}
collector: {poll_interval: 1s, initial_backfill: 50, state_file: "%STATE%"}
rules:
  - match: '(?i)e2e'
    type: e2e
    parameters: {VERSION: version, ENVIRONMENT: environment}
`

type env struct {
	srv *fakejenkins.Server
	hs  *httptest.Server
	cfg *config.Config
}

func newEnv(t *testing.T, state string) *env { return newEnvYAML(t, state, "") }

// newEnvYAML is newEnv with extra YAML appended to the configuration.
func newEnvYAML(t *testing.T, state, extra string) *env {
	t.Helper()
	srv := fakejenkins.New()
	srv.User, srv.Token = "bot", "tok"
	hs := httptest.NewServer(srv)
	t.Cleanup(hs.Close)
	y := testConfig + extra
	y = strings.ReplaceAll(y, "%URL%", hs.URL)
	y = strings.ReplaceAll(y, "%STATE%", state)
	cfg, err := config.Parse([]byte(y))
	if err != nil {
		t.Fatal(err)
	}
	return &env{srv: srv, hs: hs, cfg: cfg}
}

func (e *env) collector(t *testing.T) *Collector {
	t.Helper()
	cli, err := jenkins.New(jenkins.Options{BaseURL: e.cfg.Jenkins.URL, User: "bot", Token: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(e.cfg, cli, "test", slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// sum adds up every sample of a metric whose labels contain all of want.
func sum(t *testing.T, c *Collector, name string, want map[string]string) float64 {
	t.Helper()
	fams, err := c.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var total float64
	for _, f := range fams {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if !matches(m, want) {
				continue
			}
			switch {
			case m.Counter != nil:
				total += m.Counter.GetValue()
			case m.Gauge != nil:
				total += m.Gauge.GetValue()
			case m.Histogram != nil:
				total += float64(m.Histogram.GetSampleCount())
			}
		}
	}
	return total
}

func matches(m *dto.Metric, want map[string]string) bool {
	have := map[string]string{}
	for _, l := range m.GetLabel() {
		have[l.GetName()] = l.GetValue()
	}
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func tc(class, name, status string, dur float64) fakejenkins.Case {
	return fakejenkins.Case{ClassName: class, Name: name, Status: status, Duration: dur}
}

func poll(t *testing.T, c *Collector) {
	t.Helper()
	if err := c.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestBuildsAreCountedOnce(t *testing.T) {
	e := newEnv(t, "")
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{
		Result: "UNSTABLE", Duration: 90 * time.Second, Revision: "aaa", Queue: 3 * time.Second,
		Params: map[string]string{"VERSION": "5.0.1", "ENVIRONMENT": "qa"},
		Cases:  []fakejenkins.Case{tc("Cart", "add", "PASSED", 1), tc("Cart", "pay", "FAILED", 9), {ClassName: "Cart", Name: "gift", Status: "SKIPPED", Skipped: true}},
		Stages: []fakejenkins.Stage{{Name: "Build", Status: "SUCCESS", Duration: 20 * time.Second}, {Name: "E2E tests", Status: "UNSTABLE", Duration: 60 * time.Second}},
	})
	c := e.collector(t)
	poll(t, c)
	poll(t, c) // nothing new: must not double count

	job := map[string]string{"jenkins_job": "shop/e2e", "type": "e2e", "version": "5.0.1", "environment": "qa"}
	if got := sum(t, c, "testops_builds_total", merge(job, "result", "unstable")); got != 1 {
		t.Errorf("builds_total = %v, want 1", got)
	}
	for status, want := range map[string]float64{"passed": 1, "failed": 1, "skipped": 1} {
		if got := sum(t, c, "testops_tests_total", merge(job, "status", status)); got != want {
			t.Errorf("tests_total{%s} = %v, want %v", status, got, want)
		}
		if got := sum(t, c, "testops_last_build_tests", merge(job, "status", status)); got != want {
			t.Errorf("last_build_tests{%s} = %v, want %v", status, got, want)
		}
	}
	if got := sum(t, c, "testops_test_failures_total", map[string]string{"class": "Cart", "test": "pay"}); got != 1 {
		t.Errorf("test_failures_total = %v, want 1", got)
	}
	if got := sum(t, c, "testops_stage_duration_seconds", map[string]string{"stage": "E2E tests"}); got != 1 {
		t.Errorf("stage histogram samples = %v, want 1", got)
	}
	if got := sum(t, c, "testops_last_stage_duration_seconds", map[string]string{"stage": "E2E tests"}); got != 60 {
		t.Errorf("last_stage_duration = %v, want 60", got)
	}
	if got := sum(t, c, "testops_test_duration_seconds", map[string]string{"test": "pay"}); got != 9 {
		t.Errorf("slowest test duration = %v, want 9", got)
	}
	if got := sum(t, c, "testops_build_queue_seconds", nil); got != 1 {
		t.Errorf("queue samples = %v, want 1", got)
	}
}

func merge(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestFlakyDetectionNeedsSameRevision(t *testing.T) {
	e := newEnv(t, "")
	pass := []fakejenkins.Case{tc("Pay", "flaky", "PASSED", 1), tc("Pay", "stable", "PASSED", 1)}
	fail := []fakejenkins.Case{tc("Pay", "flaky", "FAILED", 1), tc("Pay", "stable", "PASSED", 1)}
	add := func(rev string, cases []fakejenkins.Case) {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Revision: rev, Cases: cases, NoStages: true})
	}
	add("r1", fail) // first failure: nothing to compare with
	add("r1", pass) // fail -> pass on the same revision: flaky
	add("r1", fail) // pass -> fail on the same revision: flaky
	add("r2", pass) // fail -> pass but new code: a fix, not flakiness
	c := e.collector(t)
	poll(t, c)

	if got := sum(t, c, "testops_test_flaky_transitions_total", map[string]string{"test": "flaky"}); got != 2 {
		t.Errorf("flaky transitions = %v, want 2", got)
	}
	if got := sum(t, c, "testops_test_failures_total", map[string]string{"test": "flaky"}); got != 2 {
		t.Errorf("failures = %v, want 2", got)
	}
	if got := sum(t, c, "testops_test_runs_total", map[string]string{"test": "flaky"}); got != 4 {
		t.Errorf("runs = %v, want 4", got)
	}
	if got := sum(t, c, "testops_test_failures_total", map[string]string{"test": "stable"}); got != 0 {
		t.Errorf("a test that never failed must not get series, got %v", got)
	}
}

func TestStatePreventsDoubleCountingAfterRestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, state)
	b := fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Cases: []fakejenkins.Case{tc("A", "t", "FAILED", 1)}, NoStages: true}
	e.srv.AddBuild("shop/e2e", b)
	e.srv.AddBuild("shop/e2e", b)
	poll(t, e.collector(t))

	c2 := e.collector(t) // "restart"
	poll(t, c2)
	if got := sum(t, c2, "testops_builds_total", nil); got != 0 {
		t.Errorf("restarted exporter re-counted %v builds", got)
	}
	// The snapshot gauges must still be populated after the restart.
	if got := sum(t, c2, "testops_last_build_tests", map[string]string{"status": "failed"}); got != 1 {
		t.Errorf("last_build_tests after restart = %v, want 1", got)
	}
	e.srv.AddBuild("shop/e2e", b)
	poll(t, c2)
	if got := sum(t, c2, "testops_builds_total", nil); got != 1 {
		t.Errorf("new build after restart: builds_total = %v, want 1", got)
	}
}

func TestMissingReportsAndRunningBuilds(t *testing.T) {
	e := newEnv(t, "")
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "FAILURE", Duration: time.Second, NoTests: true, NoStages: true})
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Building: true, Params: map[string]string{"VERSION": "9"}})
	c := e.collector(t)
	poll(t, c)
	if got := sum(t, c, "testops_builds_total", map[string]string{"result": "failure"}); got != 1 {
		t.Errorf("failure builds = %v, want 1", got)
	}
	if got := sum(t, c, "testops_builds_running", map[string]string{"jenkins_job": "shop/e2e"}); got != 1 {
		t.Errorf("running builds = %v, want 1", got)
	}
	if got := sum(t, c, "testops_tests_total", nil); got != 0 {
		t.Errorf("no report must yield no test series, got %v", got)
	}
	if got := sum(t, c, "testops_exporter_last_poll_success", nil); got != 1 {
		t.Errorf("last_poll_success = %v, want 1", got)
	}
}

func TestMaxSeriesCapDropsTests(t *testing.T) {
	e := newEnv(t, "")
	e.cfg.Tests.MaxSeries = 2
	var cases []fakejenkins.Case
	for _, n := range []string{"a", "b", "c", "d"} {
		cases = append(cases, tc("K", n, "FAILED", 1))
	}
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Cases: cases, NoStages: true})
	c := e.collector(t)
	poll(t, c)
	if got := sum(t, c, "testops_exporter_dropped_series_total", nil); got != 2 {
		t.Errorf("dropped = %v, want 2", got)
	}
	// Aggregates still count every failure even when per-test series are capped.
	if got := sum(t, c, "testops_tests_total", map[string]string{"status": "failed"}); got != 4 {
		t.Errorf("tests_total failed = %v, want 4", got)
	}
}

func TestDiscoveryWalksFolders(t *testing.T) {
	e := newEnv(t, "")
	for _, j := range []string{"a/b/c", "a/d", "top"} {
		e.srv.AddJob(j)
	}
	cli, _ := jenkins.New(jenkins.Options{BaseURL: e.hs.URL, User: "bot", Token: "tok"})
	jobs, err := cli.ListJobs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(jobs) != 3 {
		t.Fatalf("jobs = %+v, want 3 leaves", jobs)
	}
}
