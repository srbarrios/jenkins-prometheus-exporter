package jenkins

import "testing"

func TestCauseOf(t *testing.T) {
	cases := []struct {
		name    string
		classes []string
		want    string
	}{
		{"none", nil, CauseOther},
		{"unknown plugin", []string{"com.acme.Whatever"}, CauseOther},
		{"timer", []string{"hudson.triggers.TimerTrigger$TimerTriggerCause"}, CauseTimer},
		{"scm poll", []string{"hudson.triggers.SCMTrigger$SCMTriggerCause"}, CauseSCM},
		{"github push", []string{"com.cloudbees.jenkins.GitHubPushCause"}, CauseSCM},
		{"branch event", []string{"jenkins.branch.BranchEventCause"}, CauseSCM},
		{"user", []string{"hudson.model.Cause$UserIdCause"}, CauseUser},
		{"upstream", []string{"hudson.model.Cause$UpstreamCause"}, CauseUpstream},
		{"replay", []string{"org.jenkinsci.plugins.workflow.cps.replay.ReplayCause"}, CauseReplay},
		{"remote", []string{"hudson.model.Cause$RemoteCause"}, CauseRemote},
		{"a person beats the scm poll", []string{"hudson.triggers.SCMTrigger$SCMTriggerCause", "hudson.model.Cause$UserIdCause"}, CauseUser},
		{"upstream beats timer", []string{"hudson.triggers.TimerTrigger$TimerTriggerCause", "hudson.model.Cause$UpstreamCause"}, CauseUpstream},
	}
	for _, c := range cases {
		var in []causeJSON
		for _, cl := range c.classes {
			in = append(in, causeJSON{Class: cl})
		}
		if got := causeOf(in); got != c.want {
			t.Errorf("%s: causeOf = %q, want %q", c.name, got, c.want)
		}
	}
}
