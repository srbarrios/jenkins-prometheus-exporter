package collector

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
)

// TestEntry is one test with its verdict, as served by /api/v1/tests.
type TestEntry struct {
	JenkinsJob string            `json:"jenkins_job"`
	Type       string            `json:"type"`
	Labels     map[string]string `json:"labels,omitempty"`
	Class      string            `json:"class"`
	Test       string            `json:"test"`
	classify.Result

	// LastFailureCause is the cause found in the error message of the latest
	// failure (timeout, connection, assertion... or "unknown").
	LastFailureCause string `json:"last_failure_cause,omitempty"`

	// History is the recent outcomes, oldest first: "PPFPF" (P=pass, F=fail).
	History string `json:"history,omitempty"`
	// Revisions has one entry per outcome of History; "" when unknown.
	Revisions []string `json:"revisions,omitempty"`
}

// TestFilter selects entries for Tests.
type TestFilter struct {
	Job      string
	Type     string
	Patterns map[string]bool // empty: all
	MinScore float64
	Limit    int
	History  bool
}

// Tests returns the verdict of every tracked test of the monitored jobs,
// most flaky first.
func (c *Collector) Tests(f TestFilter) []TestEntry {
	params := c.cfg.Tests.Classification.Params()

	c.mu.Lock()
	monitored := make(map[string]struct{}, len(c.lastJobs))
	for name := range c.lastJobs {
		monitored[name] = struct{}{}
	}
	c.mu.Unlock()

	c.st.mu.Lock()
	jobs := make(map[string]*jobState, len(c.st.jobs))
	for name, js := range c.st.jobs {
		if _, ok := monitored[name]; ok && (f.Job == "" || f.Job == name) {
			jobs[name] = js
		}
	}
	c.st.mu.Unlock()

	var out []TestEntry
	for name, js := range jobs {
		js.mu.RLock()
		for key, th := range js.hist {
			if f.Type != "" && th.Type != f.Type {
				continue
			}
			res := classify.Classify(th.Out, params)
			if res.Score < f.MinScore || (len(f.Patterns) > 0 && !f.Patterns[string(res.Pattern)]) {
				continue
			}
			class, test := splitTestKey(key)
			e := TestEntry{JenkinsJob: name, Type: th.Type, Labels: th.Labels, Class: class, Test: test, Result: res, LastFailureCause: th.LastCause}
			if f.History {
				e.History = historyString(th.Out)
				for _, o := range th.Out {
					if o.Rev != "" {
						e.Revisions = make([]string, len(th.Out))
						for i, o := range th.Out {
							e.Revisions[i] = o.Rev
						}
						break
					}
				}
			}
			out = append(out, e)
		}
		js.mu.RUnlock()
	}
	sort.Slice(out, func(i, k int) bool {
		a, b := out[i], out[k]
		switch {
		case a.Score != b.Score:
			return a.Score > b.Score
		case a.JenkinsJob != b.JenkinsJob:
			return a.JenkinsJob < b.JenkinsJob
		case a.Class != b.Class:
			return a.Class < b.Class
		}
		return a.Test < b.Test
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out
}

const (
	defaultAPILimit = 1000
	maxAPILimit     = 10000
)

// TestsHandler serves GET /api/v1/tests.
//
// Query parameters (all optional): job, type, pattern (comma separated:
// flaky,regression,fixed,environmental,ambiguous), min_score (0..1),
// limit (default 1000, max 10000) and history=0 to leave out the outcomes.
func (c *Collector) TestsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !c.classificationOn() {
			http.Error(w, "test classification is disabled (tests.classification.enabled)", http.StatusNotFound)
			return
		}
		q := r.URL.Query()
		f := TestFilter{Job: q.Get("job"), Type: q.Get("type"), Limit: defaultAPILimit, History: q.Get("history") != "0"}
		if v := q.Get("pattern"); v != "" {
			f.Patterns = map[string]bool{}
			for _, p := range strings.Split(v, ",") {
				switch classify.Pattern(strings.TrimSpace(p)) {
				case classify.Flaky, classify.Regression, classify.Fixed, classify.Environmental, classify.Ambiguous:
					f.Patterns[strings.TrimSpace(p)] = true
				default:
					http.Error(w, "unknown pattern "+strconv.Quote(p), http.StatusBadRequest)
					return
				}
			}
		}
		if v := q.Get("min_score"); v != "" {
			x, err := strconv.ParseFloat(v, 64)
			if err != nil || x < 0 || x > 1 {
				http.Error(w, "min_score must be a number between 0 and 1", http.StatusBadRequest)
				return
			}
			f.MinScore = x
		}
		if v := q.Get("limit"); v != "" {
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > maxAPILimit {
				http.Error(w, "limit must be between 1 and "+strconv.Itoa(maxAPILimit), http.StatusBadRequest)
				return
			}
			f.Limit = n
		}
		tests := c.Tests(f)
		if tests == nil {
			tests = []TestEntry{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(struct {
			GeneratedAt time.Time   `json:"generated_at"`
			Count       int         `json:"count"`
			Tests       []TestEntry `json:"tests"`
		}{time.Now().UTC(), len(tests), tests})
	})
}
