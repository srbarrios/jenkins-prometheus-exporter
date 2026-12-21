package collector

import (
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

// redRun is a streak of unsuccessful builds of a job that is still waiting for
// its first green build. It is derived from data the exporter already reads
// (result, timestamp, revision), so it costs no extra request.
type redRun struct {
	Since    int64  `json:"since"`              // start of the first red build, unix ms
	Builds   int    `json:"builds"`             // red builds so far
	Revision string `json:"revision,omitempty"` // revision of the latest red build
}

// Recovery buckets: how many red builds it took and how long it took.
var (
	failedBeforeGreenBuckets = []float64{1, 2, 3, 4, 5, 8, 13, 21}
	timeToGreenBuckets       = []float64{300, 900, 1800, 3600, 7200, 14400, 28800, 86400, 172800, 604800}
)

// trackRecovery updates the red run of a job with a completed build (builds
// must arrive oldest first) and records the recovery when it turns green.
// ABORTED and NOT_BUILT builds say nothing about the health of the code.
func (c *Collector) trackRecovery(st *jobState, b jenkins.Build, dims []string) {
	rev := c.revisionOf(b)
	switch b.Result {
	case "FAILURE", "UNSTABLE":
		if st.red == nil {
			st.red = &redRun{Since: b.Timestamp.UnixMilli()}
		}
		st.red.Builds++
		st.red.Revision = rev
	case "SUCCESS":
		r := st.red
		if r == nil {
			return
		}
		c.m.FailedBeforeGreen.WithLabelValues(dims...).Observe(float64(r.Builds))
		c.m.TimeToGreen.WithLabelValues(dims...).Observe(b.Timestamp.Sub(time.UnixMilli(r.Since)).Seconds())
		if rev != "" && rev == r.Revision {
			// Green again without any code change: the red was the test
			// environment or a flaky test, not the product.
			c.m.GreenOnRerun.WithLabelValues(dims...).Inc()
		}
		st.red = nil
	}
}

// publishRed exposes how long a job has been red. It is rebuilt from the state
// on every poll, so it survives restarts.
func (c *Collector) publishRed(job string, cls config.Classification, st *jobState) {
	c.m.RedSince.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
	if st.red == nil {
		return
	}
	c.m.RedSince.WithLabelValues(c.m.Dims(job, cls.Type, cls, c.cfg.WithBuildLabels(nil, config.BuildFacts{}))...).Set(float64(st.red.Since) / 1000)
}

// revisionOf is the revision of a build as the flaky detection sees it.
func (c *Collector) revisionOf(b jenkins.Build) string {
	if p := c.cfg.Tests.RevisionParam; p != "" && b.Params[p] != "" {
		return b.Params[p]
	}
	return b.Revision
}
