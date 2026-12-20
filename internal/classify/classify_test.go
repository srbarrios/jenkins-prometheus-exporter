package classify

import (
	"strings"
	"testing"
)

// hist builds a history from "PPFP" (P=pass, F=fail) and an optional list of
// revisions, one per outcome ("" or fewer entries mean unknown).
func hist(outcomes string, revs ...string) []Outcome {
	h := make([]Outcome, len(outcomes))
	for i, c := range outcomes {
		h[i].Fail = c == 'F'
		if i < len(revs) {
			h[i].Rev = revs[i]
		}
	}
	return h
}

// same returns n copies of a revision.
func same(rev string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = rev
	}
	return out
}

func TestClassifyRules(t *testing.T) {
	p := DefaultParams()
	tests := []struct {
		name    string
		h       []Outcome
		pattern Pattern
		reason  Reason
		score   float64
	}{
		{"no failures left in the window", hist("PPPPP"), Fixed, HealedWindow, 0},
		{"fails in every observed build", hist(strings.Repeat("F", 12)), Environmental, AlwaysFailing, 0},
		{"always failing but too few builds is a regression", hist("FFFFF"), Regression, ActiveRegression, 0.05},
		{"healed after a long clean streak", hist("F" + strings.Repeat("P", 22)), Fixed, Healed, 0},
		{"failing in a row without a flip on identical code", hist("PPPFFF"), Regression, ActiveRegression, 0.05},
		{"new failure on identical code is flaky", hist("PPPPF", same("a", 5)...), Flaky, SameRevisionFlip, 0.95},
		{"regression on unchanged code is flaky, not a regression", hist("PPPFFF", same("a", 6)...), Flaky, SameRevisionFlip, 0.95},
		{"two flips on identical code", hist("PPFPP", same("a", 5)...), Flaky, SameRevisionFlip, 1},
		{"oscillation when revisions are unknown", hist("PFPFP"), Flaky, Oscillation, 0.85},
		{"burst that ended with a new revision is a fix",
			hist("PPFFFPP", "a", "a", "b", "b", "b", "c", "c"), Fixed, FixedByNewRevision, 0},
		{"rare failure in a stable history", hist(strings.Repeat("P", 10) + "F" + strings.Repeat("P", 10)), Flaky, Sporadic, 0.7},
		{"short burst then recovery", hist("PPFFFPP"), Flaky, Cluster, 0.6},
		{"long outage that is over", hist("PFFFFFFFFPP"), Fixed, FixedRegression, 0},
		{"first failure is too early to tell", hist("PPPF"), Ambiguous, TooEarly, 0.5},
		{"failed again after recovering", hist("FPF"), Ambiguous, Mixed, 0.5},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Classify(tc.h, p)
			if r.Pattern != tc.pattern || r.Reason != tc.reason || r.Score != tc.score {
				t.Fatalf("got %s/%s/%.2f, want %s/%s/%.2f (%s)", r.Pattern, r.Reason, r.Score, tc.pattern, tc.reason, tc.score, r.Text)
			}
			if r.Text == "" {
				t.Fatal("every verdict must come with an explanation")
			}
		})
	}
}

func TestStats(t *testing.T) {
	s := Compute(hist("PFFPPF", "a", "a", "a", "b", "b", "b"))
	want := Stats{Builds: 6, Failures: 3, FailureRate: 0.5, Transitions: 3, SameRevisionFlips: 2, FailStreak: 1, PassStreak: 0, MaxFailStreak: 2}
	if s != want {
		t.Fatalf("got %+v, want %+v", s, want)
	}
	if z := Compute(nil); z.Builds != 0 || z.FailureRate != 0 {
		t.Fatalf("empty history: %+v", z)
	}
}

func TestEmptyHistoryIsHealthy(t *testing.T) {
	if r := Classify(nil, DefaultParams()); r.Pattern != Fixed {
		t.Fatalf("got %s", r.Pattern)
	}
}
