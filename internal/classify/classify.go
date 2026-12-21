// Package classify decides what kind of problem a test has from its recent
// history: is it flaky, a regression that is still open, something that was
// fixed, or a test that always fails (dead test or broken environment)?
//
// The rules are deterministic and cheap, so they run inside the exporter on
// every build. Cases they cannot settle are reported as "ambiguous" so that
// something smarter (for example an LLM, see jenkins-flaky-tests-detector) can
// look at them.
//
// The package has no dependencies on Jenkins or Prometheus: it only sees a
// list of outcomes, which makes it easy to test with plain tables.
package classify

import "fmt"

// Pattern is the verdict for a test.
type Pattern string

const (
	Flaky         Pattern = "flaky"         // gives different results for the same code
	Regression    Pattern = "regression"    // broken now, in a row, since some build
	Fixed         Pattern = "fixed"         // failed before but is healthy now
	Environmental Pattern = "environmental" // fails every time: dead test or broken environment
	Ambiguous     Pattern = "ambiguous"     // the rules cannot tell; needs a closer look
)

// Reason is a short, stable code explaining the verdict. It is safe to use as
// a Prometheus label because the set is fixed.
type Reason string

const (
	SameRevisionFlip   Reason = "same_revision_flip"    // flipped pass/fail on identical code
	Oscillation        Reason = "oscillation"           // flips a lot, code revision unknown or changing
	Sporadic           Reason = "sporadic"              // rare failures, currently passing
	Cluster            Reason = "cluster"               // short burst of failures, then recovered
	Healed             Reason = "healed"                // passing for a long time after failures
	HealedWindow       Reason = "healed_window"         // no failure left in the observed window
	FixedRegression    Reason = "fixed_regression"      // long burst of failures, now passing
	FixedByNewRevision Reason = "fixed_by_new_revision" // one burst, ended when the code changed
	ActiveRegression   Reason = "active_regression"     // failing in a row right now
	AlwaysFailing      Reason = "always_failing"        // failed in every observed build
	TooEarly           Reason = "too_early"             // just started failing: not enough history
	Mixed              Reason = "mixed"                 // failed again after recovering; unclear yet
	InfraErrors        Reason = "infra_errors"          // most failures were timeouts, refused connections...
)

// Outcome is one execution of a test, oldest first in a history.
type Outcome struct {
	Fail bool
	// Rev is the code revision of the build ("" when unknown).
	Rev string
	// Infra marks a failure whose error message points at the infrastructure
	// (timeout, connection refused, out of memory...) and not at the test.
	Infra bool
}

// Params are the thresholds of the rules, expressed in builds.
type Params struct {
	FlakyMinFlips       int     // pass/fail flips that make a test flaky even without revision data
	FixedAfter          int     // consecutive passes after which old failures count as healed
	RegressionMinStreak int     // consecutive failures that make a regression
	ClusterMaxStreak    int     // longest burst still considered a flaky cluster
	SporadicMaxRate     float64 // failure rate below which isolated failures are "sporadic"
	EnvironmentalMin    int     // builds needed to call an always-failing test environmental
	InfraMinFailures    int     // failures needed before their error messages can make a test environmental
	InfraShare          float64 // share of failures with an infrastructure error that makes a test environmental
}

// DefaultParams are the defaults used by the exporter.
func DefaultParams() Params {
	return Params{FlakyMinFlips: 3, FixedAfter: 20, RegressionMinStreak: 3, ClusterMaxStreak: 6, SporadicMaxRate: 0.3, EnvironmentalMin: 10, InfraMinFailures: 3, InfraShare: 0.8}
}

// Stats are the numbers the verdict is based on.
type Stats struct {
	Builds            int     `json:"builds"`
	Failures          int     `json:"failures"`
	FailureRate       float64 `json:"failure_rate"`
	Transitions       int     `json:"transitions"`         // pass<->fail flips of any kind
	SameRevisionFlips int     `json:"same_revision_flips"` // flips between builds of the same code revision
	FailStreak        int     `json:"fail_streak"`         // consecutive failures ending now
	PassStreak        int     `json:"pass_streak"`         // consecutive passes ending now
	MaxFailStreak     int     `json:"max_fail_streak"`
	InfraFailures     int     `json:"infra_failures,omitempty"` // failures whose error message points at the infrastructure
}

// Result is the verdict for one test.
type Result struct {
	Pattern Pattern `json:"pattern"`
	// Score is how flaky the test looks, from 0 (not flaky) to 1 (flaky).
	Score  float64 `json:"score"`
	Reason Reason  `json:"reason_code"`
	// Text is a human explanation of the verdict, with the numbers.
	Text  string `json:"reason"`
	Stats Stats  `json:"stats"`
}

// Compute returns the statistics of a history.
func Compute(h []Outcome) Stats {
	s := Stats{Builds: len(h)}
	streak := 0
	for i, o := range h {
		if o.Fail {
			s.Failures++
			if o.Infra {
				s.InfraFailures++
			}
			streak++
			if streak > s.MaxFailStreak {
				s.MaxFailStreak = streak
			}
		} else {
			streak = 0
		}
		if i > 0 && o.Fail != h[i-1].Fail {
			s.Transitions++
			if o.Rev != "" && o.Rev == h[i-1].Rev {
				s.SameRevisionFlips++
			}
		}
	}
	for i := len(h) - 1; i >= 0 && h[i].Fail; i-- {
		s.FailStreak++
	}
	for i := len(h) - 1; i >= 0 && !h[i].Fail; i-- {
		s.PassStreak++
	}
	if s.Builds > 0 {
		s.FailureRate = float64(s.Failures) / float64(s.Builds)
	}
	return s
}

// Classify applies the rules, in order, to a history (oldest first).
func Classify(h []Outcome, p Params) Result {
	s := Compute(h)
	res := func(pat Pattern, score float64, why Reason, text string) Result {
		return Result{Pattern: pat, Score: score, Reason: why, Text: text, Stats: s}
	}
	if s.Builds == 0 || s.Failures == 0 {
		return res(Fixed, 0, HealedWindow, fmt.Sprintf("No failures in the last %d builds.", s.Builds))
	}
	passing := s.PassStreak > 0

	// 1. Fails every time: not flaky, it is dead or the environment is broken.
	if s.Failures == s.Builds && s.Builds >= p.EnvironmentalMin {
		return res(Environmental, 0, AlwaysFailing,
			fmt.Sprintf("Failed in all %d observed builds: a dead test or a broken environment, not a flaky test.", s.Builds))
	}
	// 2. Passing for long: whatever happened before is healed.
	if passing && s.PassStreak >= p.FixedAfter {
		return res(Fixed, 0, Healed,
			fmt.Sprintf("Has passed the last %d builds after earlier failures.", s.PassStreak))
	}
	// 2b. The error messages say it is the infrastructure (timeouts, refused
	// connections...): the test is fine, the environment is not.
	if p.InfraMinFailures > 0 && s.Failures >= p.InfraMinFailures && float64(s.InfraFailures) >= p.InfraShare*float64(s.Failures) {
		return res(Environmental, 0, InfraErrors,
			fmt.Sprintf("%d of %d failures were infrastructure errors (timeouts, connection or resource problems): the environment, not the test or the code.", s.InfraFailures, s.Failures))
	}
	// 3. Failing in a row now, and never flipping on identical code: a regression.
	if !passing && s.FailStreak >= p.RegressionMinStreak && s.SameRevisionFlips == 0 {
		return res(Regression, 0.05, ActiveRegression,
			fmt.Sprintf("Failing for the last %d builds in a row.", s.FailStreak))
	}
	// 4. Different result for identical code is the definition of flaky.
	if s.SameRevisionFlips >= 1 {
		score := 0.95
		if s.SameRevisionFlips >= 2 {
			score = 1
		}
		return res(Flaky, score, SameRevisionFlip,
			fmt.Sprintf("Flipped between pass and fail %d time(s) on the same code revision.", s.SameRevisionFlips))
	}
	// 5. Many flips, but the code changed in between (or revisions are unknown).
	if s.Transitions >= p.FlakyMinFlips {
		return res(Flaky, 0.85, Oscillation,
			fmt.Sprintf("Flipped between pass and fail %d times in the last %d builds.", s.Transitions, s.Builds))
	}
	if passing {
		// 6. One burst of failures that ended when the code changed was a fix.
		if s.Transitions <= 2 && firstPassChangedRevision(h) {
			return res(Fixed, 0, FixedByNewRevision,
				fmt.Sprintf("Failed for %d builds and has passed since the code changed.", s.MaxFailStreak))
		}
		// 7. Rare failures in a stable history.
		if s.FailureRate < p.SporadicMaxRate {
			return res(Flaky, 0.7, Sporadic,
				fmt.Sprintf("Failed %d of %d builds (%.0f%%) and is passing now, without a code change explaining it.", s.Failures, s.Builds, 100*s.FailureRate))
		}
		// 8. Short burst, then recovery.
		if s.MaxFailStreak <= p.ClusterMaxStreak {
			return res(Flaky, 0.6, Cluster,
				fmt.Sprintf("Failed %d builds in a row, then recovered, without a code change explaining it.", s.MaxFailStreak))
		}
		// 9. A long outage that is over.
		return res(Fixed, 0, FixedRegression,
			fmt.Sprintf("Was broken for %d builds in a row and passes now.", s.MaxFailStreak))
	}
	// Failing now, for less than a regression streak.
	if s.Transitions >= 2 {
		return res(Ambiguous, 0.5, Mixed,
			fmt.Sprintf("Failed again after recovering (%d flips in %d builds); the pattern is not clear yet.", s.Transitions, s.Builds))
	}
	return res(Ambiguous, 0.5, TooEarly,
		fmt.Sprintf("Failing for the last %d build(s); not enough history to tell a regression from a flaky test.", s.FailStreak))
}

// firstPassChangedRevision reports whether the first pass after the last
// failure came with a different (known) code revision than that failure.
func firstPassChangedRevision(h []Outcome) bool {
	last := -1
	for i := len(h) - 1; i >= 0; i-- {
		if h[i].Fail {
			last = i
			break
		}
	}
	if last < 0 || last+1 >= len(h) {
		return false
	}
	a, b := h[last].Rev, h[last+1].Rev
	return a != "" && b != "" && a != b
}
