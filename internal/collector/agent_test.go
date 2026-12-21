package collector

import (
	"strings"
	"testing"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
)

func TestAgentLabel(t *testing.T) {
	e := newEnvYAML(t, "", `
build_labels:
  agent: agent
  agent_aliases:
    - {match: '^k8s-agent-[a-z0-9]+$', as: k8s-pod}
`)
	add := func(node, status string) {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: node, Freestyle: true,
			Cases: []fakejenkins.Case{tc("c", "t", status, 1)}, NoStages: true})
	}
	add("linux-1", "PASSED")
	add("linux-1", "FAILED")
	add("", "PASSED")
	add("k8s-agent-a1b2c", "PASSED")
	add("k8s-agent-z9y8x", "PASSED")
	c := e.collector(t)
	poll(t, c)

	for agent, want := range map[string]float64{"linux-1": 2, "built-in": 1, "k8s-pod": 2} {
		if got := sum(t, c, "testops_builds_total", map[string]string{"agent": agent}); got != want {
			t.Errorf("builds on %s = %v, want %v", agent, got, want)
		}
	}
	if got := sum(t, c, "testops_tests_total", map[string]string{"agent": "linux-1", "status": "failed"}); got != 1 {
		t.Errorf("failed tests on linux-1 = %v, want 1", got)
	}
	// Ephemeral agents collapse into one value: cardinality stays bounded.
	if n := seriesCount(t, c, "testops_builds_total"); n > 3*2 {
		t.Errorf("builds_total has %d series, the alias should keep it bounded", n)
	}
	if v := e.cfg.Classify("shop/e2e").Params[config.ParamAgent]; v != "agent" {
		t.Errorf("agent label not registered, got %q", v)
	}
}

func TestAgentLabelOffByDefault(t *testing.T) {
	e := newEnv(t, "")
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: "linux-1", NoStages: true, NoTests: true})
	c := e.collector(t)
	poll(t, c)
	for _, l := range e.cfg.LabelNames() {
		if l == "agent" {
			t.Fatal("agent label present although build_labels.agent is empty")
		}
	}
}

func TestAgentLabelClashIsRejected(t *testing.T) {
	_, err := config.Parse([]byte(strings.Join([]string{
		`jenkins: {url: "http://x"}`,
		`rules: [{match: e2e, type: e2e, parameters: {NODE: agent}}]`,
		`build_labels: {agent: agent}`}, "\n")))
	if err == nil || !strings.Contains(err.Error(), "agent") {
		t.Fatalf("expected a clash error, got %v", err)
	}
}

func TestCauseLabel(t *testing.T) {
	e := newEnvYAML(t, "", `
build_labels:
  cause: trigger
`)
	for _, cause := range []string{
		"hudson.triggers.TimerTrigger$TimerTriggerCause", "hudson.triggers.TimerTrigger$TimerTriggerCause",
		"hudson.model.Cause$UserIdCause", "hudson.triggers.SCMTrigger$SCMTriggerCause", "",
	} {
		e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Cause: cause, NoStages: true, NoTests: true})
	}
	c := e.collector(t)
	poll(t, c)
	for cause, want := range map[string]float64{"timer": 2, "user": 1, "scm": 1, "other": 1} {
		if got := sum(t, c, "testops_builds_total", map[string]string{"trigger": cause}); got != want {
			t.Errorf("builds triggered by %s = %v, want %v", cause, got, want)
		}
	}
}

func TestAgentAndCauseTogether(t *testing.T) {
	e := newEnvYAML(t, "", `
build_labels: {agent: agent, cause: trigger}
`)
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: "a1", Freestyle: true,
		Cause: "hudson.model.Cause$UserIdCause", NoStages: true, NoTests: true})
	c := e.collector(t)
	poll(t, c)
	if got := sum(t, c, "testops_builds_total", map[string]string{"agent": "a1", "trigger": "user"}); got != 1 {
		t.Errorf("builds = %v, want 1", got)
	}
}

// Pipeline builds have no builtOn and declarative stages report no execNode: the
// agent comes from the first "Running on" line of the console log.
func TestAgentOfPipelineBuildsComesFromTheLog(t *testing.T) {
	e := newEnvYAML(t, "", "build_labels: {agent: agent}\n")
	st := []fakejenkins.Stage{{Name: "Test", Status: "SUCCESS", Duration: time.Second}}
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: "agent-1", Stages: st, NoTests: true})
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: "", Stages: st, NoTests: true})
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: "SUCCESS", Duration: time.Second, Node: "agent-1", NoStages: true, NoTests: true})
	c := e.collector(t)
	poll(t, c)
	for agent, want := range map[string]float64{"agent-1": 2, "built-in": 1, "unknown": 0} {
		if got := sum(t, c, "testops_builds_total", map[string]string{"agent": agent}); got != want {
			t.Errorf("builds on %s = %v, want %v", agent, got, want)
		}
	}
}
