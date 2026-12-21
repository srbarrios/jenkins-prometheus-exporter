package config

import (
	"reflect"
	"strings"
	"testing"
)

const base = "jenkins:\n  url: http://jenkins.local\n"

func TestDefaultsAndEnvExpansion(t *testing.T) {
	t.Setenv("JTOKEN", "s3cret")
	c, err := Parse([]byte(base + "  user: bot\n  token: ${JTOKEN}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Jenkins.Token != "s3cret" {
		t.Errorf("token not expanded: %q", c.Jenkins.Token)
	}
	if c.Listen != ":9118" || c.Collector.PollInterval.String() != "1m0s" || c.DefaultType != "other" || c.Tests.FlakyMode != "revision" {
		t.Errorf("unexpected defaults: %+v", c)
	}
	if !*c.Tests.Enabled || !*c.Stages.Enabled {
		t.Error("tests and stages must be enabled by default")
	}
}

func TestClassifyNamedGroupsAndLabels(t *testing.T) {
	c, err := Parse([]byte(base + `
rules:
  - name: e2e
    match: '^(?P<project>[^/]+)/e2e/(?P<pipeline>.+)$'
    type: e2e
    labels: {team: qe}
    parameters: {VERSION: version, TARGET: environment}
  - match: 'unit$'
    type: unit
`))
	if err != nil {
		t.Fatal(err)
	}
	got := c.Classify("shop/e2e/nightly")
	if got.Type != "e2e" || got.Labels["project"] != "shop" || got.Labels["pipeline"] != "nightly" || got.Labels["team"] != "qe" {
		t.Errorf("bad classification: %+v", got)
	}
	if got.Params["VERSION"] != "version" {
		t.Errorf("params not carried: %+v", got.Params)
	}
	if c.Classify("shop/unit").Type != "unit" {
		t.Error("regex ending in $ must keep working")
	}
	if c.Classify("misc").Type != "other" {
		t.Error("unmatched job must use default_type")
	}
	want := []string{"environment", "pipeline", "project", "team", "version"}
	if !reflect.DeepEqual(c.LabelNames(), want) {
		t.Errorf("label schema = %v, want %v", c.LabelNames(), want)
	}
}

func TestSuiteTypeOverride(t *testing.T) {
	c, err := Parse([]byte(base + "suites:\n  - match: '\\.it\\.'\n    type: integration\n"))
	if err != nil {
		t.Fatal(err)
	}
	if c.SuiteType("com.x.it.OrderTest", "unit") != "integration" || c.SuiteType("com.x.Foo", "unit") != "unit" {
		t.Error("suite override not applied")
	}
}

func TestDiscoveryFilters(t *testing.T) {
	c, err := Parse([]byte(base + "discovery:\n  include: ['^shop/']\n  exclude: ['/sandbox']\n"))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"shop/e2e": true, "shop/sandbox/x": false, "other/e2e": false} {
		if got := c.Discovery.Selected(name); got != want {
			t.Errorf("Selected(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestInvalidConfigurations(t *testing.T) {
	cases := map[string]string{
		"missing url":       "listen: ':1'\n",
		"bad regex":         base + "rules:\n  - match: '('\n    type: x\n",
		"rule without type": base + "rules:\n  - match: x\n",
		"reserved label":    base + "rules:\n  - match: x\n    type: t\n    labels: {job: a}\n",
		"unknown field":     base + "nope: 1\n",
		"bad flaky mode":    base + "tests:\n  flaky_mode: sometimes\n",
	}
	for name, y := range cases {
		if _, err := Parse([]byte(y)); err == nil {
			t.Errorf("%s: expected an error", name)
		} else if strings.TrimSpace(err.Error()) == "" {
			t.Errorf("%s: empty error", name)
		}
	}
}

func TestClassificationDefaultsAndOverrides(t *testing.T) {
	c, err := Parse([]byte(base))
	if err != nil {
		t.Fatal(err)
	}
	k := c.Tests.Classification
	if !*k.Enabled || k.Window != 50 || k.FixedAfter != 20 || k.RegressionMinStreak != 3 || k.EnvironmentalMin != 10 {
		t.Errorf("unexpected defaults: %+v", k)
	}
	if p := k.Params(); p.FlakyMinFlips != 3 || p.ClusterMaxStreak != 6 || p.SporadicMaxRate != 0.3 {
		t.Errorf("unexpected params: %+v", p)
	}

	c, err = Parse([]byte(base + "tests:\n  classification: {window: 30, fixed_after: 10, regression_min_streak: 5}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if k := c.Tests.Classification; k.Window != 30 || k.FixedAfter != 10 || k.RegressionMinStreak != 5 || k.FlakyMinFlips != 3 {
		t.Errorf("overrides not applied or defaults lost: %+v", k)
	}
}

func TestInvalidClassification(t *testing.T) {
	for name, y := range map[string]string{
		"window too small":          "{window: 2}",
		"window too large":          "{window: 1000}",
		"negative threshold":        "{regression_min_streak: -1}",
		"rate above one":            "{sporadic_max_rate: 1.5}",
		"fixed_after over window":   "{window: 10, fixed_after: 20}",
		"environmental over window": "{window: 10, fixed_after: 5, environmental_min_builds: 20}",
		"unknown key":               "{windo: 10}",
	} {
		if _, err := Parse([]byte(base + "tests:\n  classification: " + y + "\n")); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestRecentBuildsLimit(t *testing.T) {
	for y, ok := range map[string]bool{"0": true, "20": true, "100": true, "-1": false, "101": false} {
		_, err := Parse([]byte(base + "collector:\n  recent_builds: " + y + "\n"))
		if (err == nil) != ok {
			t.Errorf("recent_builds %s: err = %v, want ok=%v", y, err, ok)
		}
	}
}
