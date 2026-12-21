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

func TestInfraErrorsRule(t *testing.T) {
	p := DefaultParams()
	mk := func(pattern string, infra string) []Outcome {
		var h []Outcome
		for i, c := range pattern {
			h = append(h, Outcome{Fail: c == 'F', Rev: string(rune('a' + i/2)), Infra: c == 'F' && infra[i] == 'I'})
		}
		return h
	}
	// flips on identical code would be flaky, but 4 of 4 failures are timeouts
	got := Classify(mk("PFPFPFPF", "-I-I-I-I"), p)
	if got.Pattern != Environmental || got.Reason != InfraErrors || got.Stats.InfraFailures != 4 {
		t.Errorf("all infra: %s/%s %+v", got.Pattern, got.Reason, got.Stats)
	}
	// 3 of 4 is below the 80% share: stays flaky
	if got := Classify(mk("PFPFPFPF", "-I-I-I-A"), p); got.Pattern != Flaky {
		t.Errorf("75%% infra: %s, want flaky", got.Pattern)
	}
	// too few failures to trust the messages
	if got := Classify(mk("PFPFPPPP", "-I-I----"), p); got.Reason == InfraErrors {
		t.Errorf("two failures must not be enough: %s", got.Reason)
	}
	// healed tests stay fixed, whatever they failed with
	h := mk("FFFF"+"PPPPPPPPPPPPPPPPPPPP", "IIII"+"--------------------")
	if got := Classify(h, p); got.Pattern != Fixed {
		t.Errorf("healed: %s, want fixed", got.Pattern)
	}
}
