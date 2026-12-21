// Package collector turns Jenkins build data into Prometheus metrics.
package collector

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
)

const ns = "testops"

// Metrics groups every metric the exporter publishes.
//
// All build/test/stage metrics share the same "dimension" labels:
// jenkins_job, type and the user-defined labels coming from the config rules
// (team, environment, version, ...). Keeping one schema means every panel
// can be filtered by the same variables.
type Metrics struct {
	Registry *prometheus.Registry

	custom []string // custom label names (sorted), after jenkins_job and type

	// Build level (counters and histograms: use rate()/increase()).
	BuildsTotal   *prometheus.CounterVec
	BuildDuration *prometheus.HistogramVec
	BuildQueue    *prometheus.HistogramVec
	BuildsRunning *prometheus.GaugeVec

	// Last completed build snapshot (gauges replaced on every new build).
	LastBuildInfo      *prometheus.GaugeVec
	LastBuildTimestamp *prometheus.GaugeVec
	LastBuildDuration  *prometheus.GaugeVec
	LastBuildTests     *prometheus.GaugeVec

	// The last collector.recent_builds builds of each job, one series set per build.
	RecentBuildInfo      *prometheus.GaugeVec
	RecentBuildTimestamp *prometheus.GaugeVec
	RecentBuildDuration  *prometheus.GaugeVec
	RecentBuildTests     *prometheus.GaugeVec

	// Test level.
	TestsTotal   *prometheus.CounterVec
	TestFailures *prometheus.CounterVec
	FailureCause *prometheus.CounterVec
	TestRuns     *prometheus.CounterVec
	TestFlaky    *prometheus.CounterVec
	TestDuration *prometheus.GaugeVec
	TestClass    *prometheus.GaugeVec
	TestScore    *prometheus.GaugeVec
	TestFailing  *prometheus.GaugeVec

	// Stage level.
	StageDuration     *prometheus.HistogramVec
	StageRuns         *prometheus.CounterVec
	LastStageDuration *prometheus.GaugeVec

	// Recovery: how fast a red job gets green again.
	FailedBeforeGreen *prometheus.HistogramVec
	TimeToGreen       *prometheus.HistogramVec
	GreenOnRerun      *prometheus.CounterVec
	RedSince          *prometheus.GaugeVec

	// Jenkins capacity: queue and executors (controller-wide).
	QueueItems      *prometheus.GaugeVec
	QueueOldestWait prometheus.Gauge
	Executors       *prometheus.GaugeVec
	NodesOffline    prometheus.Gauge
	NodeOffline     *prometheus.GaugeVec

	// Exporter self-observability.
	PollDuration   prometheus.Gauge
	LastPoll       prometheus.Gauge
	LastPollOK     prometheus.Gauge
	PollErrors     *prometheus.CounterVec
	JobsMonitored  prometheus.Gauge
	BuildsIngested prometheus.Counter
	DroppedSeries  prometheus.Counter
}

func newMetrics(cfg *config.Config, version string) *Metrics {
	reg := prometheus.NewRegistry()
	reg.MustRegister(collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))

	m := &Metrics{Registry: reg, custom: cfg.LabelNames()}
	dims := append([]string{"jenkins_job", "type"}, m.custom...)
	with := func(extra ...string) []string {
		out := make([]string, 0, len(dims)+len(extra))
		out = append(out, dims...)
		return append(out, extra...)
	}

	cv := func(name, help string, labels []string) *prometheus.CounterVec {
		v := prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Name: name, Help: help}, labels)
		reg.MustRegister(v)
		return v
	}
	gv := func(name, help string, labels []string) *prometheus.GaugeVec {
		v := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: name, Help: help}, labels)
		reg.MustRegister(v)
		return v
	}
	hv := func(name, help string, buckets []float64, labels []string) *prometheus.HistogramVec {
		v := prometheus.NewHistogramVec(prometheus.HistogramOpts{Namespace: ns, Name: name, Help: help, Buckets: buckets}, labels)
		reg.MustRegister(v)
		return v
	}

	m.BuildsTotal = cv("builds_total", "Completed builds, by result (success, unstable, failure, aborted, not_built).", with("result"))
	m.BuildDuration = hv("build_duration_seconds", "Duration of completed builds.", cfg.Buckets.Build, dims)
	m.BuildQueue = hv("build_queue_seconds", "Time completed builds waited in the queue (needs Pipeline Stage View).", cfg.Buckets.Queue, dims)
	m.FailedBeforeGreen = hv("failed_builds_before_green", "Unsuccessful builds in a row (failure or unstable) that preceded a green build. 1 = fixed at the first retry.", failedBeforeGreenBuckets, dims)
	m.TimeToGreen = hv("time_to_green_seconds", "Time from the start of the first unsuccessful build of a streak to the start of the build that turned the job green.", timeToGreenBuckets, dims)
	m.GreenOnRerun = cv("green_on_rerun_total", "Times a job turned green again on the same code revision it had failed on: the failure was the environment or a flaky test, not a code change.", dims)
	m.RedSince = gv("job_red_since_timestamp_seconds", "Start time (unix seconds) of the first unsuccessful build of the job's current red streak. Absent while the job is green. Parameter-based labels are empty.", dims)
	m.BuildsRunning = gv("builds_running", "Builds currently running.", dims)

	m.LastBuildInfo = gv("last_build_info", "Last completed build of each job (value is always 1; build number, result and revision are labels).", with("build", "result", "revision"))
	m.LastBuildTimestamp = gv("last_build_timestamp_seconds", "Start time of the last completed build (unix seconds).", dims)
	m.LastBuildDuration = gv("last_build_duration_seconds", "Duration of the last completed build.", dims)
	m.LastBuildTests = gv("last_build_tests", "Tests of the last completed build, by status (passed, failed, skipped).", with("status"))

	recent := func(extra ...string) []string { return with(append([]string{"build"}, extra...)...) }
	m.RecentBuildInfo = gv("recent_build_info", "Recent completed builds of each job (value is always 1; result and revision are labels). Bounded by collector.recent_builds.", recent("result", "revision"))
	m.RecentBuildTimestamp = gv("recent_build_timestamp_seconds", "Start time of a recent build (unix seconds).", recent())
	m.RecentBuildDuration = gv("recent_build_duration_seconds", "Duration of a recent build.", recent())
	m.RecentBuildTests = gv("recent_build_tests", "Tests of a recent build, by status (passed, failed, skipped). Absent for builds without a test report.", recent("status"))

	m.QueueItems = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "jenkins_queue_items", Help: "Builds waiting in the Jenkins queue, by state: waiting (for a free executor), blocked, stuck, other (quiet period...)."}, []string{"state"})
	m.QueueOldestWait = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "jenkins_queue_oldest_wait_seconds", Help: "How long the oldest build that waits for an executor has been in the queue (0 when none)."})
	m.Executors = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "jenkins_executors", Help: "Executors by state: busy, idle (both on online nodes) and offline (on offline nodes: capacity you are paying for and cannot use)."}, []string{"state"})
	m.NodesOffline = prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Name: "jenkins_nodes_offline", Help: "Number of agents that are offline."})
	m.NodeOffline = prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Name: "jenkins_node_offline", Help: "1 for every agent that is offline right now (the series disappears when it comes back)."}, []string{"node"})
	reg.MustRegister(m.QueueItems, m.QueueOldestWait, m.Executors, m.NodesOffline, m.NodeOffline)

	m.TestsTotal = cv("tests_total", "Test cases executed, by status (passed, failed, skipped), summed over builds.", with("status"))
	m.TestFailures = cv("test_failures_total", "Failures per test case. Only tests that failed at least once are exported.", with("class", "test"))
	m.FailureCause = cv("test_failure_causes_total", "Failed test executions grouped by the cause found in their error message (timeout, connection, assertion... see tests.failure_causes). Not per test, so the series count stays small.", with("cause"))
	m.TestRuns = cv("test_runs_total", "Executions per test case, counted since the test first failed (denominator for failure ratio).", with("class", "test"))
	m.TestFlaky = cv("test_flaky_transitions_total", "Pass/fail flips of a test between consecutive builds of the same code revision.", with("class", "test"))
	m.TestDuration = gv("test_duration_seconds", "Duration of the slowest tests of the last completed build.", with("class", "test"))

	m.TestClass = gv("test_classification", "Verdict for every test that has failed, from the rules in docs/classification.md. Value is always 1; pattern (flaky, regression, fixed, environmental, ambiguous) and reason are labels.", with("class", "test", "pattern", "reason"))
	m.TestScore = gv("test_flakiness_score", "How flaky a test looks, from 0 (not flaky) to 1 (flaky), for every test that has failed.", with("class", "test"))
	m.TestFailing = gv("test_failing_builds", "Builds in a row in which the test has failed up to the latest build (0 = passing now). Only exported for tests that failed at least once.", with("class", "test"))

	m.StageDuration = hv("stage_duration_seconds", "Duration of pipeline stages (time waiting for input excluded).", cfg.Buckets.Stage, with("stage"))
	m.StageRuns = cv("stage_runs_total", "Pipeline stage executions, by result.", with("stage", "result"))
	m.LastStageDuration = gv("last_stage_duration_seconds", "Stage durations of the last completed build.", with("stage"))

	g := func(name, help string) prometheus.Gauge {
		x := prometheus.NewGauge(prometheus.GaugeOpts{Namespace: ns, Subsystem: "exporter", Name: name, Help: help})
		reg.MustRegister(x)
		return x
	}
	m.PollDuration = g("poll_duration_seconds", "Duration of the last Jenkins poll.")
	m.LastPoll = g("last_poll_timestamp_seconds", "Unix time of the last finished poll.")
	m.LastPollOK = g("last_poll_success", "1 if the last poll had no errors, 0 otherwise.")
	m.JobsMonitored = g("jobs", "Jobs currently monitored.")
	m.PollErrors = prometheus.NewCounterVec(prometheus.CounterOpts{Namespace: ns, Subsystem: "exporter", Name: "poll_errors_total",
		Help: "Errors while polling Jenkins, by phase (discovery, builds, tests, stages, state)."}, []string{"phase"})
	m.BuildsIngested = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "exporter", Name: "builds_ingested_total", Help: "Builds processed by the exporter."})
	m.DroppedSeries = prometheus.NewCounter(prometheus.CounterOpts{Namespace: ns, Subsystem: "exporter", Name: "dropped_series_total",
		Help: "Per-test series dropped because tests.max_series was reached."})
	reg.MustRegister(m.PollErrors, m.BuildsIngested, m.DroppedSeries)

	info := prometheus.NewGaugeVec(prometheus.GaugeOpts{Namespace: ns, Subsystem: "exporter", Name: "build_info", Help: "Exporter version."}, []string{"version"})
	info.WithLabelValues(version).Set(1)
	reg.MustRegister(info)
	return m
}

// Dims builds the shared label values for a job/type and the build parameters.
func (m *Metrics) Dims(job, typ string, cls config.Classification, params map[string]string) []string {
	out := make([]string, 0, 2+len(m.custom))
	out = append(out, job, typ)
	paramByLabel := map[string]string{}
	for p, l := range cls.Params {
		if v, ok := params[p]; ok {
			paramByLabel[l] = v
		}
	}
	for _, name := range m.custom {
		if v, ok := paramByLabel[name]; ok {
			out = append(out, v)
		} else {
			out = append(out, cls.Labels[name])
		}
	}
	return out
}

// join returns a new slice dims+extra (never aliases dims).
func join(dims []string, extra ...string) []string {
	out := make([]string, 0, len(dims)+len(extra))
	out = append(out, dims...)
	return append(out, extra...)
}

// resetJobSnapshots drops the "last build" gauges of a job before refreshing.
func (m *Metrics) resetJobSnapshots(job string) {
	l := prometheus.Labels{"jenkins_job": job}
	m.LastBuildInfo.DeletePartialMatch(l)
	m.LastBuildTimestamp.DeletePartialMatch(l)
	m.LastBuildDuration.DeletePartialMatch(l)
	m.LastBuildTests.DeletePartialMatch(l)
	m.LastStageDuration.DeletePartialMatch(l)
	m.TestDuration.DeletePartialMatch(l)
}

// forgetJob removes every gauge of a job that disappeared from Jenkins.
// Counters and histograms are kept: they are history.
func (m *Metrics) forgetJob(job string) {
	m.resetJobSnapshots(job)
	m.BuildsRunning.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
	m.TestClass.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
	m.TestScore.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
	m.TestFailing.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
	m.dropRecent(job)
	m.RedSince.DeletePartialMatch(prometheus.Labels{"jenkins_job": job})
}
