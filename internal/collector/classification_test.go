package collector

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
)

// The scenario has 12 builds; the code revision changes at builds 3, 6, 10
// and 12. Each test has one letter per build: P(ass) or F(ail).
var scenarioRevs = []string{"a", "a", "b", "b", "b", "c", "c", "c", "c", "d", "d", "e"}

var scenario = []struct{ class, test, outcomes string }{
	{"Dead", "always", "FFFFFFFFFFFF"},   // never passes
	{"Reg", "broken", "PPPPPPPPPFFF"},    // broke at build 10 and stays broken
	{"Flaky", "test", "PFPPPPPPPPPP"},    // failed once on the same code as a pass
	{"Fixed", "fast", "PPFFFPPPPPPP"},    // broke with a new revision, fixed with the next
	{"Early", "fail", "PPPPPPPPPPPF"},    // started failing in the last build
	{"Stable", "always", "PPPPPPPPPPPP"}, // never failed: must have no verdict
}

// addScenario adds builds [from, to) of the scenario to a job.
func addScenario(e *env, job string, from, to int) {
	for i := from; i < to; i++ {
		var cases []fakejenkins.Case
		for _, s := range scenario {
			status := "PASSED"
			if s.outcomes[i] == 'F' {
				status = "FAILED"
			}
			cases = append(cases, tc(s.class, s.test, status, 1))
		}
		e.srv.AddBuild(job, fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Revision: scenarioRevs[i], Cases: cases, NoStages: true})
	}
}

// verdict reads the classification series of one test.
func verdict(t *testing.T, c *Collector, class, test string) (pattern, reason string, score float64) {
	t.Helper()
	fams, err := c.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, f := range fams {
		if f.GetName() != "testops_test_classification" {
			continue
		}
		for _, m := range f.GetMetric() {
			if !matches(m, map[string]string{"class": class, "test": test}) {
				continue
			}
			n++
			for _, l := range m.GetLabel() {
				switch l.GetName() {
				case "pattern":
					pattern = l.GetValue()
				case "reason":
					reason = l.GetValue()
				}
			}
		}
	}
	if n > 1 {
		t.Fatalf("%s.%s has %d verdict series, want at most 1", class, test, n)
	}
	score = sum(t, c, "testops_test_flakiness_score", map[string]string{"class": class, "test": test})
	return pattern, reason, score
}

func TestEveryFailedTestGetsAVerdict(t *testing.T) {
	e := newEnv(t, "")
	addScenario(e, "shop/e2e", 0, 12)
	c := e.collector(t)
	poll(t, c)

	want := []struct {
		class, test, pattern, reason string
		score                        float64
	}{
		{"Dead", "always", "environmental", "always_failing", 0},
		{"Reg", "broken", "regression", "active_regression", 0.05},
		{"Flaky", "test", "flaky", "same_revision_flip", 0.95},
		{"Fixed", "fast", "fixed", "fixed_by_new_revision", 0},
		{"Early", "fail", "ambiguous", "too_early", 0.5},
	}
	for _, w := range want {
		p, r, s := verdict(t, c, w.class, w.test)
		if p != w.pattern || r != w.reason || s != w.score {
			t.Errorf("%s.%s = %s/%s/%.2f, want %s/%s/%.2f", w.class, w.test, p, r, s, w.pattern, w.reason, w.score)
		}
	}
	if p, _, _ := verdict(t, c, "Stable", "always"); p != "" {
		t.Errorf("a test that never failed must have no verdict, got %q", p)
	}
	// The flaky counter and the verdict agree on the same-revision flip.
	if got := sum(t, c, "testops_test_flaky_transitions_total", map[string]string{"class": "Flaky", "test": "test"}); got != 1 {
		t.Errorf("flaky transitions = %v, want 1", got)
	}
}

func TestVerdictsSurviveARestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, state)
	addScenario(e, "shop/e2e", 0, 12)
	poll(t, e.collector(t))

	c2 := e.collector(t) // new process, same state file, no poll yet
	if p, r, _ := verdict(t, c2, "Reg", "broken"); p != "regression" || r != "active_regression" {
		t.Fatalf("verdict after restart = %s/%s, want regression/active_regression", p, r)
	}
	poll(t, c2) // nothing new: nothing is counted twice (counters restart at 0, as Prometheus expects)
	if got := sum(t, c2, "testops_test_failures_total", map[string]string{"class": "Reg", "test": "broken"}); got != 0 {
		t.Errorf("failures after restart = %v, want 0 (builds were already counted)", got)
	}
	if p, r, _ := verdict(t, c2, "Reg", "broken"); p != "regression" || r != "active_regression" {
		t.Errorf("verdict after polling again = %s/%s", p, r)
	}
	if p, _, _ := verdict(t, c2, "Flaky", "test"); p != "flaky" {
		t.Errorf("flaky verdict lost after restart, got %q", p)
	}
}

func TestVerdictChangesAsBuildsArrive(t *testing.T) {
	// Small window so the whole life of a test fits in a few builds.
	e := newEnvYAML(t, "", "tests: {classification: {window: 5, fixed_after: 3, environmental_min_builds: 5}}\n")
	add := func(status, rev string) {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Revision: rev, NoStages: true,
			Cases: []fakejenkins.Case{tc("T", "x", status, 1), tc("T", "stable", "PASSED", 1)}})
	}
	c := e.collector(t)

	add("PASSED", "a")
	add("FAILED", "b")
	poll(t, c)
	if p, r, _ := verdict(t, c, "T", "x"); p != "ambiguous" || r != "too_early" {
		t.Fatalf("after the first failure: %s/%s", p, r)
	}
	add("FAILED", "b")
	add("FAILED", "c")
	poll(t, c)
	if p, r, _ := verdict(t, c, "T", "x"); p != "regression" || r != "active_regression" {
		t.Fatalf("after three failures in a row: %s/%s", p, r)
	}
	for i := 0; i < 4; i++ {
		add("PASSED", "d")
	}
	poll(t, c)
	if p, r, _ := verdict(t, c, "T", "x"); p != "fixed" {
		t.Fatalf("after recovering: %s/%s", p, r)
	}
	add("PASSED", "d")
	add("PASSED", "d")
	poll(t, c)
	if p, _, _ := verdict(t, c, "T", "x"); p != "" {
		t.Fatalf("once the window has no failure the verdict must disappear, got %q", p)
	}
	if n := len(c.Tests(TestFilter{History: true})); n != 0 {
		t.Fatalf("API still lists %d healed test(s)", n)
	}
}

type apiTest struct {
	JenkinsJob string            `json:"jenkins_job"`
	Type       string            `json:"type"`
	Labels     map[string]string `json:"labels"`
	Class      string            `json:"class"`
	Test       string            `json:"test"`
	Pattern    string            `json:"pattern"`
	Score      float64           `json:"score"`
	ReasonCode string            `json:"reason_code"`
	Reason     string            `json:"reason"`
	History    string            `json:"history"`
	Revisions  []string          `json:"revisions"`
	Stats      struct {
		Builds   int `json:"builds"`
		Failures int `json:"failures"`
	} `json:"stats"`
}

type apiResp struct {
	Count int       `json:"count"`
	Tests []apiTest `json:"tests"`
}

func TestTestsAPI(t *testing.T) {
	e := newEnv(t, "")
	addScenario(e, "shop/e2e", 0, 12)
	c := e.collector(t)
	poll(t, c)
	h := c.TestsHandler()

	get := func(query string) (int, apiResp) {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tests"+query, nil))
		var r apiResp
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &r); err != nil {
				t.Fatalf("invalid JSON: %v\n%s", err, rec.Body)
			}
		}
		return rec.Code, r
	}

	code, all := get("")
	if code != 200 || all.Count != 5 {
		t.Fatalf("all: code %d count %d, want 200 and 5", code, all.Count)
	}
	if first := all.Tests[0]; first.Test != "test" || first.Class != "Flaky" || first.Score != 0.95 {
		t.Errorf("tests must be ordered by score, most flaky first; got %s.%s %.2f", first.Class, first.Test, first.Score)
	}
	_, amb := get("?pattern=ambiguous")
	if amb.Count != 1 {
		t.Fatalf("ambiguous count = %d, want 1", amb.Count)
	}
	one := amb.Tests[0]
	if one.Class != "Early" || one.JenkinsJob != "shop/e2e" || one.Type != "e2e" || one.ReasonCode != "too_early" || one.Reason == "" {
		t.Errorf("unexpected entry %+v", one)
	}
	if one.History != "PPPPPPPPPPPF" || len(one.Revisions) != 12 || one.Revisions[11] != "e" {
		t.Errorf("history %q revisions %v", one.History, one.Revisions)
	}
	if one.Stats.Builds != 12 || one.Stats.Failures != 1 {
		t.Errorf("stats %+v", one.Stats)
	}
	if _, fl := get("?pattern=flaky,regression"); fl.Count != 2 {
		t.Errorf("flaky,regression count = %d, want 2", fl.Count)
	}
	if _, hi := get("?min_score=0.9"); hi.Count != 1 {
		t.Errorf("min_score=0.9 count = %d, want 1", hi.Count)
	}
	if _, lim := get("?limit=2"); lim.Count != 2 {
		t.Errorf("limit=2 count = %d, want 2", lim.Count)
	}
	if _, nh := get("?history=0&pattern=ambiguous"); nh.Tests[0].History != "" {
		t.Error("history=0 must leave the outcomes out")
	}
	if _, none := get("?job=other"); none.Count != 0 || none.Tests == nil {
		t.Errorf("unknown job must give an empty list, got %+v", none)
	}
	for _, bad := range []string{"?pattern=wat", "?min_score=2", "?limit=0", "?limit=x"} {
		if code, _ := get(bad); code != http.StatusBadRequest {
			t.Errorf("%s: code %d, want 400", bad, code)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/tests", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST: code %d, want 405", rec.Code)
	}
}

func TestClassificationCanBeDisabled(t *testing.T) {
	e := newEnvYAML(t, "", "tests: {classification: {enabled: false}}\n")
	addScenario(e, "shop/e2e", 0, 12)
	c := e.collector(t)
	poll(t, c)
	if p, _, _ := verdict(t, c, "Reg", "broken"); p != "" {
		t.Errorf("verdict published although classification is disabled: %q", p)
	}
	rec := httptest.NewRecorder()
	c.TestsHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/tests", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("code %d, want 404", rec.Code)
	}
	// The rest of the metrics keep working.
	if got := sum(t, c, "testops_test_failures_total", map[string]string{"class": "Reg", "test": "broken"}); got != 3 {
		t.Errorf("failures = %v, want 3", got)
	}
}
