package collector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
)

func failing(msg string) []fakejenkins.Case {
	return []fakejenkins.Case{{ClassName: "Pay", Name: "charge", Status: "FAILED", Duration: 1, ErrorDetails: msg}}
}

func TestFailureCausesAreCounted(t *testing.T) {
	e := newEnv(t, "")
	for _, msg := range []string{
		"java.net.SocketTimeoutException: Read timed out",
		"org.opentest4j.AssertionFailedError: expected: <1> but was: <2>",
		"Connection refused (Connection refused)",
		"something never seen before",
		"",
	} {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Cases: failing(msg), NoStages: true})
	}
	c := e.collector(t)
	poll(t, c)
	for cause, want := range map[string]float64{"timeout": 1, "assertion": 1, "connection": 1, "other": 1, "unknown": 1} {
		if got := sum(t, c, "testops_test_failure_causes_total", map[string]string{"cause": cause}); got != want {
			t.Errorf("cause %s = %v, want %v", cause, got, want)
		}
	}
}

// Failures that are timeouts and refused connections make the test
// environmental even though it flips and would otherwise look flaky.
func TestInfraErrorsMakeTheVerdictEnvironmental(t *testing.T) {
	e := newEnv(t, "")
	for i, st := range []string{"PASSED", "FAILED", "PASSED", "FAILED", "PASSED", "FAILED", "PASSED", "FAILED"} {
		cs := []fakejenkins.Case{tc("Pay", "charge", st, 1)}
		if st == "FAILED" {
			cs = failing("Connection reset by peer")
		}
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Revision: "r" + string(rune('a'+i/2)), Cases: cs, NoStages: true})
	}
	c := e.collector(t)
	poll(t, c)
	got := c.Tests(TestFilter{})
	if len(got) != 1 {
		t.Fatalf("tests = %d, want 1", len(got))
	}
	if got[0].Pattern != "environmental" || got[0].Reason != "infra_errors" {
		t.Errorf("verdict = %s/%s, want environmental/infra_errors (%s)", got[0].Pattern, got[0].Reason, got[0].Text)
	}
	if got[0].LastFailureCause != "connection" || got[0].Stats.InfraFailures != 4 {
		t.Errorf("cause %q, infra failures %d; want connection, 4", got[0].LastFailureCause, got[0].Stats.InfraFailures)
	}
}

func TestAssertionFailuresKeepTheirVerdict(t *testing.T) {
	e := newEnv(t, "")
	for i, st := range []string{"PASSED", "FAILED", "PASSED", "FAILED", "PASSED", "FAILED"} {
		cs := []fakejenkins.Case{tc("Pay", "charge", st, 1)}
		if st == "FAILED" {
			cs = failing("AssertionError: expected 5 but was 6")
		}
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Revision: "r" + string(rune('a'+i/2)), Cases: cs, NoStages: true})
	}
	c := e.collector(t)
	poll(t, c)
	if got := c.Tests(TestFilter{}); len(got) != 1 || got[0].Pattern != "flaky" {
		t.Fatalf("want one flaky test, got %+v", got)
	}
}

func TestInfraMarkSurvivesARestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, state)
	for i := 0; i < 4; i++ {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Revision: "r", Cases: failing("Read timed out"), NoStages: true})
	}
	poll(t, e.collector(t))
	c2 := e.collector(t)
	poll(t, c2) // nothing new: only the persisted history is used
	got := c2.Tests(TestFilter{})
	if len(got) != 1 || got[0].Stats.InfraFailures != 4 || got[0].LastFailureCause != "timeout" {
		t.Fatalf("after restart: %+v", got)
	}
}

func TestFailureCausesCanBeDisabled(t *testing.T) {
	e := newEnvYAML(t, "", "tests:\n  failure_causes: {enabled: false}\n")
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Cases: failing("Read timed out"), NoStages: true})
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_test_failure_causes_total", nil); n != 0 {
		t.Errorf("causes counted although disabled: %v", n)
	}
}

func TestCustomCauseRules(t *testing.T) {
	e := newEnvYAML(t, "", `
tests:
  failure_causes:
    rules:
      - {cause: payment_gateway, match: 'PSP-\d+', infra: true}
`)
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second, Cases: failing("PSP-504 upstream"), NoStages: true})
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_test_failure_causes_total", map[string]string{"cause": "payment_gateway"}); n != 1 {
		t.Errorf("payment_gateway = %v, want 1", n)
	}
}

// A number in an assertion must not turn a real regression into "environment".
func TestAssertionMentioningA500IsNotInfra(t *testing.T) {
	e := newEnv(t, "")
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second,
		Cases: failing("AssertionFailedError: expected: <200> but was: <500>"), NoStages: true})
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "UNSTABLE", Duration: time.Second,
		Cases: failing("HTTP status 503 Service Unavailable"), NoStages: true})
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_test_failure_causes_total", map[string]string{"cause": "assertion"}); n != 1 {
		t.Errorf("assertion = %v, want 1", n)
	}
	if n := sum(t, c, "testops_test_failure_causes_total", map[string]string{"cause": "server_error"}); n != 1 {
		t.Errorf("server_error = %v, want 1", n)
	}
}
