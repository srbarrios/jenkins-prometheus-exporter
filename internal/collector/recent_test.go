package collector

import (
	"path/filepath"
	"sort"
	"strconv"
	"testing"
)

// builds returns the build numbers that have a testops_recent_build_info series.
func builds(t *testing.T, c *Collector) []int {
	t.Helper()
	fams, err := c.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out []int
	for _, f := range fams {
		if f.GetName() != "testops_recent_build_info" {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "build" {
					n, _ := strconv.Atoi(l.GetValue())
					out = append(out, n)
				}
			}
		}
	}
	sort.Ints(out)
	return out
}

func seriesCount(t *testing.T, c *Collector, name string) int {
	t.Helper()
	fams, err := c.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() == name {
			return len(f.GetMetric())
		}
	}
	return 0
}

func TestFailingBuildsInARow(t *testing.T) {
	e := newEnv(t, "")
	addScenario(e, "shop/e2e", 0, 12)
	c := e.collector(t)
	poll(t, c)

	want := map[string]float64{"Dead/always": 12, "Reg/broken": 3, "Early/fail": 1, "Flaky/test": 0, "Fixed/fast": 0}
	for k, v := range want {
		var class, test string
		for i := range k {
			if k[i] == '/' {
				class, test = k[:i], k[i+1:]
			}
		}
		if got := sum(t, c, "testops_test_failing_builds", map[string]string{"class": class, "test": test}); got != v {
			t.Errorf("%s failing builds = %v, want %v", k, got, v)
		}
	}
	if n := seriesCount(t, c, "testops_test_failing_builds"); n != 5 {
		t.Errorf("series = %d, want 5 (a test that never failed has none)", n)
	}
}

func TestRecentBuildsAreBoundedAndNewestKept(t *testing.T) {
	e := newEnv(t, "")
	n := 4
	e.cfg.Collector.RecentBuilds = &n
	addScenario(e, "shop/e2e", 0, 12)
	c := e.collector(t)
	poll(t, c)

	got := builds(t, c)
	if len(got) != 4 || got[0] != 9 || got[3] != 12 {
		t.Fatalf("recent builds = %v, want [9 10 11 12]", got)
	}
	// Build 12: Dead, Reg and Early fail; Flaky, Fixed and Stable pass.
	if f := sum(t, c, "testops_recent_build_tests", map[string]string{"build": "12", "status": "failed"}); f != 3 {
		t.Errorf("failed tests of build 12 = %v, want 3", f)
	}
	if p := sum(t, c, "testops_recent_build_tests", map[string]string{"build": "12", "status": "passed"}); p != 3 {
		t.Errorf("passed tests of build 12 = %v, want 3", p)
	}
	if r := sum(t, c, "testops_recent_build_info", map[string]string{"build": "12", "result": "success", "revision": "e"}); r != 1 {
		t.Errorf("build 12 info = %v, want 1 with result success and revision e", r)
	}
	if ts := sum(t, c, "testops_recent_build_timestamp_seconds", map[string]string{"build": "12"}); ts <= 0 {
		t.Errorf("timestamp = %v", ts)
	}

	// A new build pushes the oldest one out; series do not pile up.
	addScenario(e, "shop/e2e", 0, 1)
	poll(t, c)
	got = builds(t, c)
	if len(got) != 4 || got[0] != 10 || got[3] != 13 {
		t.Errorf("after a new build = %v, want [10 11 12 13]", got)
	}
	if n := seriesCount(t, c, "testops_recent_build_tests"); n != 12 {
		t.Errorf("recent_build_tests series = %d, want 12 (4 builds x 3 statuses)", n)
	}
}

func TestRecentBuildsSurviveARestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, state)
	addScenario(e, "shop/e2e", 0, 12)
	poll(t, e.collector(t))

	c2 := e.collector(t) // new process, no poll yet
	got := builds(t, c2)
	if len(got) != 12 || got[11] != 12 {
		t.Fatalf("recent builds after restart = %v, want the 12 ingested builds", got)
	}
}

func TestRecentBuildsCanBeDisabled(t *testing.T) {
	e := newEnv(t, "")
	n := 0
	e.cfg.Collector.RecentBuilds = &n
	addScenario(e, "shop/e2e", 0, 3)
	c := e.collector(t)
	poll(t, c)
	if got := builds(t, c); len(got) != 0 {
		t.Errorf("recent builds = %v, want none", got)
	}
}

func TestRecentBuildsDefault(t *testing.T) {
	e := newEnv(t, "")
	if *e.cfg.Collector.RecentBuilds != 20 {
		t.Errorf("default recent_builds = %d, want 20", *e.cfg.Collector.RecentBuilds)
	}
}
