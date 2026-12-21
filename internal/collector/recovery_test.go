package collector

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
)

func at(min int) time.Time { return time.Unix(1_700_000_000, 0).Add(time.Duration(min) * time.Minute) }

func addResult(e *env, result, rev string, minute int) {
	e.srv.AddBuild("shop/e2e", fakejenkins.Build{Result: result, Revision: rev, Timestamp: at(minute), Duration: time.Minute, NoStages: true, NoTests: true})
}

func histSum(t *testing.T, c *Collector, name string) float64 {
	t.Helper()
	fams, err := c.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	var total float64
	for _, f := range fams {
		if f.GetName() == name {
			for _, m := range f.GetMetric() {
				total += m.Histogram.GetSampleSum()
			}
		}
	}
	return total
}

func TestRecoveryAfterRerunOnSameRevision(t *testing.T) {
	e := newEnv(t, "")
	addResult(e, "SUCCESS", "a", 0)
	addResult(e, "FAILURE", "b", 10)
	addResult(e, "UNSTABLE", "b", 20)
	addResult(e, "ABORTED", "b", 25) // says nothing about code health
	addResult(e, "SUCCESS", "b", 40) // green on the same revision: a rerun fixed it
	c := e.collector(t)
	poll(t, c)

	if n := sum(t, c, "testops_failed_builds_before_green", nil); n != 1 {
		t.Fatalf("recoveries = %v, want 1", n)
	}
	if s := histSum(t, c, "testops_failed_builds_before_green"); s != 2 {
		t.Errorf("failed builds before green = %v, want 2", s)
	}
	if s := histSum(t, c, "testops_time_to_green_seconds"); s != 30*60 {
		t.Errorf("time to green = %v s, want 1800 (first red at minute 10, green at 40)", s)
	}
	if n := sum(t, c, "testops_green_on_rerun_total", nil); n != 1 {
		t.Errorf("green on rerun = %v, want 1", n)
	}
	if n := seriesCount(t, c, "testops_job_red_since_timestamp_seconds"); n != 0 {
		t.Errorf("red_since while green = %d series, want 0", n)
	}
}

func TestRecoveryAfterFixOnNewRevisionIsNotARerun(t *testing.T) {
	e := newEnv(t, "")
	addResult(e, "FAILURE", "b", 0)
	addResult(e, "SUCCESS", "c", 30) // new commit fixed it
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_green_on_rerun_total", nil); n != 0 {
		t.Errorf("green on rerun = %v, want 0", n)
	}
	if n := sum(t, c, "testops_time_to_green_seconds", nil); n != 1 {
		t.Errorf("recoveries = %v, want 1", n)
	}
}

func TestRedSinceAndRestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	e := newEnv(t, state)
	addResult(e, "SUCCESS", "a", 0)
	addResult(e, "FAILURE", "b", 10)
	addResult(e, "FAILURE", "b", 20)
	c := e.collector(t)
	poll(t, c)
	want := float64(at(10).Unix())
	if got := sum(t, c, "testops_job_red_since_timestamp_seconds", nil); got != want {
		t.Fatalf("red since = %v, want %v", got, want)
	}

	// Restart: the streak and its gauge come back from the state.
	c2 := e.collector(t)
	poll(t, c2)
	if got := sum(t, c2, "testops_job_red_since_timestamp_seconds", nil); got != want {
		t.Fatalf("red since after restart = %v, want %v", got, want)
	}
	// The job recovers after the restart: the streak started before it counts.
	addResult(e, "SUCCESS", "b", 50)
	poll(t, c2)
	if s := histSum(t, c2, "testops_time_to_green_seconds"); s != 40*60 {
		t.Errorf("time to green across a restart = %v s, want 2400", s)
	}
	if n := seriesCount(t, c2, "testops_job_red_since_timestamp_seconds"); n != 0 {
		t.Errorf("red_since after recovery = %d series, want 0", n)
	}
}

func TestNeverRedJobHasNoRecovery(t *testing.T) {
	e := newEnv(t, "")
	addResult(e, "SUCCESS", "a", 0)
	addResult(e, "SUCCESS", "b", 10)
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_time_to_green_seconds", nil); n != 0 {
		t.Errorf("recoveries = %v, want 0", n)
	}
}
