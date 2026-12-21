package collector

import (
	"strings"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
)

// testHist is the recent history of one tracked test, the input of the
// classifier. Only tests that failed at least once have one, so memory is
// bounded by tests.max_series x tests.classification.window.
type testHist struct {
	Type   string            // test type of the last build that ran it
	Labels map[string]string // custom labels (version, environment...) of that build
	Out    []classify.Outcome
	Seen   int // value of jobState.reports when the test last ran

	LastCause string // cause of the most recent failure ("" if none known)
}

// record appends an outcome, creating the history on the first failure.
//
// A test is only tracked from its first failure, so every earlier build the
// exporter saw is known to have passed. Those are filled in as passes
// (capped by the window); the one just before this build inherits the previous
// build's revision, which keeps a pass->fail flip on the same code detectable.
func (js *jobState) record(key, typ string, labels map[string]string, o classify.Outcome, cause string, window int) {
	js.mu.Lock()
	defer js.mu.Unlock()
	th := js.hist[key]
	if th == nil {
		th = &testHist{}
		js.hist[key] = th
		pad := js.reports
		if pad > window-1 {
			pad = window - 1
		}
		th.Out = make([]classify.Outcome, pad, pad+1)
		if pad > 0 {
			th.Out[pad-1].Rev = js.Revision
		}
	}
	th.Type, th.Labels, th.Seen = typ, labels, js.reports+1
	if o.Fail && cause != "" {
		th.LastCause = cause
	}
	th.Out = append(th.Out, o)
	if len(th.Out) > window {
		th.Out = th.Out[len(th.Out)-window:]
	}
}

// historyString renders outcomes as "PPFP" (P=pass, F=fail), oldest first.
func historyString(out []classify.Outcome) string {
	var b strings.Builder
	for _, o := range out {
		if o.Fail {
			b.WriteByte('F')
		} else {
			b.WriteByte('P')
		}
	}
	return b.String()
}

// persistString is historyString for the state file: 'I' is a failure that
// was caused by the infrastructure. The API keeps showing plain F.
func persistString(out []classify.Outcome) string {
	var b strings.Builder
	for _, o := range out {
		switch {
		case o.Fail && o.Infra:
			b.WriteByte('I')
		case o.Fail:
			b.WriteByte('F')
		default:
			b.WriteByte('P')
		}
	}
	return b.String()
}
