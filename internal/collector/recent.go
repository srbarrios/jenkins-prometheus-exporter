package collector

import (
	"github.com/prometheus/client_golang/prometheus"
	"strconv"

	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

// recentBuild is one entry of the "recent builds" list of a job. It is kept
// in memory and in the state file, so the list survives a restart.
type recentBuild struct {
	Number    int               `json:"n"`
	Result    string            `json:"result"`
	Revision  string            `json:"rev,omitempty"`
	Timestamp int64             `json:"ts"`
	Duration  float64           `json:"dur"`
	Type      string            `json:"type"`
	Labels    map[string]string `json:"labels,omitempty"`
	HasTests  bool              `json:"has_tests,omitempty"`
	Passed    float64           `json:"passed,omitempty"`
	Failed    float64           `json:"failed,omitempty"`
	Skipped   float64           `json:"skipped,omitempty"`
}

func recentBuildOf(b jenkins.Build, result, typ string, labels map[string]string, t *testAgg) recentBuild {
	rb := recentBuild{Number: b.Number, Result: result, Revision: b.Revision, Timestamp: b.Timestamp.Unix(),
		Duration: b.Duration.Seconds(), Type: typ, Labels: labels}
	if t != nil {
		rb.HasTests, rb.Passed, rb.Failed, rb.Skipped = true, t.passed, t.failed, t.skipped
	}
	return rb
}

func (c *Collector) recentLimit() int { return *c.cfg.Collector.RecentBuilds }

// recordRecent adds a freshly counted build to the job's list and republishes it.
func (c *Collector) recordRecent(job string, st *jobState, rb recentBuild) {
	n := c.recentLimit()
	if n == 0 {
		return
	}
	list := make([]recentBuild, 0, len(st.recent)+1)
	for _, old := range st.recent {
		if old.Number != rb.Number {
			list = append(list, old)
		}
	}
	list = append(list, rb)
	if len(list) > n {
		list = list[len(list)-n:]
	}
	st.recent = list
	c.publishRecent(job, st)
}

// publishRecent replaces every recent-build series of a job from its list.
func (c *Collector) publishRecent(job string, st *jobState) {
	c.m.dropRecent(job)
	n := c.recentLimit()
	list := st.recent
	if len(list) > n {
		list = list[len(list)-n:]
	}
	for _, rb := range list {
		dims := []string{job, rb.Type}
		for _, name := range c.m.custom {
			dims = append(dims, rb.Labels[name])
		}
		build := strconv.Itoa(rb.Number)
		c.m.RecentBuildInfo.WithLabelValues(join(dims, build, rb.Result, rb.Revision)...).Set(1)
		c.m.RecentBuildTimestamp.WithLabelValues(join(dims, build)...).Set(float64(rb.Timestamp))
		c.m.RecentBuildDuration.WithLabelValues(join(dims, build)...).Set(rb.Duration)
		if rb.HasTests {
			c.m.RecentBuildTests.WithLabelValues(join(dims, build, "passed")...).Set(rb.Passed)
			c.m.RecentBuildTests.WithLabelValues(join(dims, build, "failed")...).Set(rb.Failed)
			c.m.RecentBuildTests.WithLabelValues(join(dims, build, "skipped")...).Set(rb.Skipped)
		}
	}
}

// restoreRecent republishes the lists after a restart.
func (c *Collector) restoreRecent() {
	if c.recentLimit() == 0 {
		return
	}
	c.st.mu.Lock()
	jobs := make(map[string]*jobState, len(c.st.jobs))
	for name, js := range c.st.jobs {
		jobs[name] = js
	}
	c.st.mu.Unlock()
	for job, js := range jobs {
		c.publishRecent(job, js)
	}
}

func (m *Metrics) dropRecent(job string) {
	l := prometheus.Labels{"jenkins_job": job}
	m.RecentBuildInfo.DeletePartialMatch(l)
	m.RecentBuildTimestamp.DeletePartialMatch(l)
	m.RecentBuildDuration.DeletePartialMatch(l)
	m.RecentBuildTests.DeletePartialMatch(l)
}
