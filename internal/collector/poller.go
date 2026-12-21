package collector

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

// Collector polls Jenkins and keeps the Prometheus metrics up to date.
type Collector struct {
	cfg *config.Config
	cli *jenkins.Client
	m   *Metrics
	st  *State
	log *slog.Logger

	mu       sync.Mutex
	lastJobs map[string]struct{}
}

// New creates a collector. version is exported as testops_exporter_build_info.
func New(cfg *config.Config, cli *jenkins.Client, version string, log *slog.Logger) (*Collector, error) {
	st, err := newState(cfg.Collector.StateFile)
	if err != nil {
		return nil, err
	}
	c := &Collector{cfg: cfg, cli: cli, m: newMetrics(cfg, version), st: st, log: log, lastJobs: map[string]struct{}{}}
	c.restoreClassifications()
	c.restoreRecent()
	return c, nil
}

// Registry returns the Prometheus registry to expose.
func (c *Collector) Registry() *prometheus.Registry { return c.m.Registry }

// Run polls until ctx is cancelled.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(c.cfg.Collector.PollInterval)
	defer t.Stop()
	for {
		if err := c.Poll(ctx); err != nil {
			c.log.Warn("poll finished with errors", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Poll runs one full collection cycle.
func (c *Collector) Poll(ctx context.Context) error {
	start := time.Now()
	var errCount atomic.Int64

	jobs, err := c.discover(ctx)
	if err != nil {
		errCount.Add(1)
		c.m.PollErrors.WithLabelValues("discovery").Inc()
		c.log.Error("job discovery failed; using previous job list", "err", err)
		jobs = c.previousJobs()
	}
	c.reconcile(jobs)
	c.m.JobsMonitored.Set(float64(len(jobs)))
	c.collectCapacity(ctx)

	work := make(chan jenkins.Job)
	var wg sync.WaitGroup
	for i := 0; i < c.cfg.Collector.Concurrency; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range work {
				if err := c.processJob(ctx, j); err != nil && ctx.Err() == nil {
					errCount.Add(1)
					c.log.Error("job failed", "job", j.FullName, "err", err)
				}
			}
		}()
	}
	for _, j := range jobs {
		work <- j
	}
	close(work)
	wg.Wait()

	if err := c.st.save(); err != nil {
		errCount.Add(1)
		c.m.PollErrors.WithLabelValues("state").Inc()
		c.log.Error("saving state failed", "err", err)
	}

	c.m.PollDuration.Set(time.Since(start).Seconds())
	c.m.LastPoll.Set(float64(time.Now().Unix()))
	if errCount.Load() == 0 {
		c.m.LastPollOK.Set(1)
		c.log.Debug("poll done", "jobs", len(jobs), "took", time.Since(start))
		return nil
	}
	c.m.LastPollOK.Set(0)
	return errors.New(strconv.FormatInt(errCount.Load(), 10) + " error(s) during poll")
}

func (c *Collector) previousJobs() []jenkins.Job {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]jenkins.Job, 0, len(c.lastJobs))
	for name := range c.lastJobs {
		out = append(out, jenkins.Job{FullName: name, Path: jenkins.JobPath(name)})
	}
	return out
}

// reconcile drops gauges of jobs that are no longer monitored.
func (c *Collector) reconcile(jobs []jenkins.Job) {
	now := make(map[string]struct{}, len(jobs))
	for _, j := range jobs {
		now[j.FullName] = struct{}{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for name := range c.lastJobs {
		if _, ok := now[name]; !ok {
			c.m.forgetJob(name)
		}
	}
	c.lastJobs = now
}

// discover returns the jobs to monitor. If explicit jobs are configured and no
// include pattern is given, Jenkins is not walked at all.
func (c *Collector) discover(ctx context.Context) ([]jenkins.Job, error) {
	d := &c.cfg.Discovery
	seen := map[string]jenkins.Job{}
	for _, name := range d.Jobs {
		seen[name] = jenkins.Job{FullName: name, Path: jenkins.JobPath(name)}
	}
	if len(d.Jobs) == 0 || len(d.Include) > 0 {
		all, err := c.cli.ListJobs(ctx)
		if err != nil {
			return nil, err
		}
		for _, j := range all {
			if d.Selected(j.FullName) {
				seen[j.FullName] = j
			}
		}
	}
	out := make([]jenkins.Job, 0, len(seen))
	for _, j := range seen {
		out = append(out, j)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].FullName < out[k].FullName })
	return out, nil
}

// processJob ingests the builds of one job that were not seen yet.
func (c *Collector) processJob(ctx context.Context, job jenkins.Job) error {
	builds, err := c.cli.Builds(ctx, job.Path, c.cfg.Collector.MaxBuildsPerJob)
	if err != nil {
		c.m.PollErrors.WithLabelValues("builds").Inc()
		return err
	}
	cls := c.cfg.Classify(job.FullName)
	st := c.st.job(job.FullName)

	c.m.BuildsRunning.DeletePartialMatch(prometheus.Labels{"jenkins_job": job.FullName})
	for _, b := range builds {
		if b.Building {
			c.resolveNode(ctx, job.Path+"/"+strconv.Itoa(b.Number), &b, nil)
			c.m.BuildsRunning.WithLabelValues(c.m.Dims(job.FullName, cls.Type, cls, c.cfg.WithBuildLabels(b.Params, config.BuildFacts{Node: b.Node, NodeKnown: b.NodeKnown, Cause: b.Cause}))...).Inc()
		}
	}

	// Completed builds, oldest first.
	var done []jenkins.Build
	for i := len(builds) - 1; i >= 0; i-- {
		if !builds[i].Building && builds[i].Result != "" {
			done = append(done, builds[i])
		}
	}
	if len(done) == 0 {
		return nil
	}
	newest := done[len(done)-1].Number

	var pending []jenkins.Build
	for _, b := range done {
		if b.Number > st.LastBuild {
			pending = append(pending, b)
		}
	}
	if st.LastBuild == 0 && len(pending) > c.cfg.Collector.InitialBackfill {
		pending = pending[len(pending)-c.cfg.Collector.InitialBackfill:]
	}

	for _, b := range pending {
		if err := c.ingest(ctx, job, cls, st, b, true, b.Number == newest); err != nil {
			return err
		}
		st.LastBuild = b.Number
		c.m.BuildsIngested.Inc()
	}
	c.publishRed(job.FullName, cls, st)
	// Already counted before a restart, but the snapshot gauges are empty.
	if st.gaugeBuild != newest {
		for _, b := range done {
			if b.Number == newest {
				return c.ingest(ctx, job, cls, st, b, false, true)
			}
		}
	}
	return nil
}

// ingest fetches everything about a build first and only then touches the
// metrics, so a failed request never leaves half-counted builds behind.
//
//	count:  update counters/histograms (build is being seen for the first time)
//	latest: refresh the "last build" gauges
func (c *Collector) ingest(ctx context.Context, job jenkins.Job, cls config.Classification, st *jobState, b jenkins.Build, count, latest bool) error {
	path := job.Path + "/" + strconv.Itoa(b.Number)

	var stages *jenkins.Stages
	if *c.cfg.Stages.Enabled {
		s, err := c.cli.Stages(ctx, path)
		switch {
		case err == nil:
			stages = s
		case errors.Is(err, jenkins.ErrNotFound):
		default:
			c.m.PollErrors.WithLabelValues("stages").Inc()
			return err
		}
	}
	c.resolveNode(ctx, path, &b, stages)
	b.Params = c.cfg.WithBuildLabels(b.Params, config.BuildFacts{Node: b.Node, NodeKnown: b.NodeKnown, Cause: b.Cause})
	var report *jenkins.TestReport
	if *c.cfg.Tests.Enabled {
		r, err := c.cli.TestReport(ctx, path)
		switch {
		case err == nil:
			report = r
		case errors.Is(err, jenkins.ErrNotFound):
		default:
			c.m.PollErrors.WithLabelValues("tests").Inc()
			return err
		}
	}

	dims := c.m.Dims(job.FullName, cls.Type, cls, b.Params)
	result := strings.ToLower(b.Result)
	if latest {
		c.m.resetJobSnapshots(job.FullName)
		c.m.LastBuildInfo.WithLabelValues(join(dims, strconv.Itoa(b.Number), result, b.Revision)...).Set(1)
		c.m.LastBuildTimestamp.WithLabelValues(dims...).Set(float64(b.Timestamp.Unix()))
		c.m.LastBuildDuration.WithLabelValues(dims...).Set(b.Duration.Seconds())
		st.gaugeBuild = b.Number
	}
	if count {
		c.trackRecovery(st, b, dims)
		c.m.BuildsTotal.WithLabelValues(join(dims, result)...).Inc()
		if b.Duration > 0 {
			c.m.BuildDuration.WithLabelValues(dims...).Observe(b.Duration.Seconds())
		}
		if stages != nil && stages.Queue > 0 {
			c.m.BuildQueue.WithLabelValues(dims...).Observe(stages.Queue.Seconds())
		}
	}

	if stages != nil {
		for _, s := range stages.Stages {
			if c.cfg.Stages.StageExcluded(s.Name) || s.Status == "NOT_EXECUTED" || s.Status == "IN_PROGRESS" || s.Status == "PAUSED_PENDING_INPUT" {
				continue
			}
			if count {
				c.m.StageDuration.WithLabelValues(join(dims, s.Name)...).Observe(s.Duration.Seconds())
				c.m.StageRuns.WithLabelValues(join(dims, s.Name, stageResult(s.Status))...).Inc()
			}
			if latest {
				c.m.LastStageDuration.WithLabelValues(join(dims, s.Name)...).Set(s.Duration.Seconds())
			}
		}
	}

	var totals *testAgg
	if report != nil {
		t := c.applyTests(job, cls, st, b, report, count, latest)
		totals = &t
	}
	if count {
		c.recordRecent(job.FullName, st, recentBuildOf(b, result, cls.Type, c.labelMap(dims), totals))
	}
	return nil
}

func stageResult(status string) string {
	switch status {
	case "FAILED":
		return "failure"
	default:
		return strings.ToLower(status)
	}
}

type testAgg struct{ passed, failed, skipped float64 }

func (c *Collector) applyTests(job jenkins.Job, cls config.Classification, st *jobState, b jenkins.Build, report *jenkins.TestReport, count, latest bool) testAgg {
	cfg := c.cfg
	revision := b.Revision
	if p := cfg.Tests.RevisionParam; p != "" && b.Params[p] != "" {
		revision = b.Params[p]
	}
	sameRevision := revision != "" && revision == st.Revision

	byType := map[string]*testAgg{}
	nowFailed := map[string]struct{}{}
	var touched []touchedTest
	var slowest []jenkins.TestCase

	for _, tc := range report.Cases {
		typ := cfg.SuiteType(tc.ClassName, cls.Type)
		a := byType[typ]
		if a == nil {
			a = &testAgg{}
			byType[typ] = a
		}
		if tc.IsSkipped() {
			a.skipped++
			continue
		}
		failed := tc.Failed()
		if failed {
			a.failed++
		} else {
			a.passed++
		}
		if latest {
			slowest = append(slowest, tc)
		}

		key := testKey(tc.ClassName, tc.Name)
		if failed {
			nowFailed[key] = struct{}{}
		}
		if !count {
			continue
		}
		var cause string
		var infra bool
		if failed && *cfg.Tests.FailureCauses.Enabled {
			cause, infra = cfg.FailureCause(truncate(tc.ErrorDetails, 4000))
			c.m.FailureCause.WithLabelValues(join(c.m.Dims(job.FullName, typ, cls, b.Params), cause)...).Inc()
		}
		trackKey := job.FullName + keySep + key
		tracked := c.st.isTracked(trackKey)
		if failed && !tracked {
			if c.st.track(trackKey, cfg.Tests.MaxSeries) {
				tracked = true
			} else {
				c.m.DroppedSeries.Inc()
			}
		}
		if !tracked {
			continue
		}
		dims := c.m.Dims(job.FullName, typ, cls, b.Params)
		lv := join(dims, tc.ClassName, tc.Name)
		c.m.TestRuns.WithLabelValues(lv...).Inc()
		if c.classificationOn() {
			st.record(key, typ, c.labelMap(dims), classify.Outcome{Fail: failed, Rev: revision, Infra: infra}, cause, cfg.Tests.Classification.Window)
			touched = append(touched, touchedTest{key: key, class: tc.ClassName, name: tc.Name, dims: dims})
		}
		if failed {
			c.m.TestFailures.WithLabelValues(lv...).Inc()
		}
		_, wasFailed := st.failed[key]
		if st.hasReport && wasFailed != failed && (cfg.Tests.FlakyMode == "any" || sameRevision) {
			c.m.TestFlaky.WithLabelValues(lv...).Inc()
		}
	}

	for typ, a := range byType {
		d := c.m.Dims(job.FullName, typ, cls, b.Params)
		if count {
			c.m.TestsTotal.WithLabelValues(join(d, "passed")...).Add(a.passed)
			c.m.TestsTotal.WithLabelValues(join(d, "failed")...).Add(a.failed)
			c.m.TestsTotal.WithLabelValues(join(d, "skipped")...).Add(a.skipped)
		}
		if latest {
			c.m.LastBuildTests.WithLabelValues(join(d, "passed")...).Set(a.passed)
			c.m.LastBuildTests.WithLabelValues(join(d, "failed")...).Set(a.failed)
			c.m.LastBuildTests.WithLabelValues(join(d, "skipped")...).Set(a.skipped)
		}
	}

	if latest && cfg.Tests.TopSlowest > 0 {
		sort.Slice(slowest, func(i, k int) bool { return slowest[i].Duration > slowest[k].Duration })
		if len(slowest) > cfg.Tests.TopSlowest {
			slowest = slowest[:cfg.Tests.TopSlowest]
		}
		for _, tc := range slowest {
			d := c.m.Dims(job.FullName, cfg.SuiteType(tc.ClassName, cls.Type), cls, b.Params)
			c.m.TestDuration.WithLabelValues(join(d, tc.ClassName, tc.Name)...).Set(tc.Duration)
		}
	}

	if count {
		st.failed = nowFailed
		st.Revision = revision
		st.hasReport = true
		st.reports++
		if c.classificationOn() {
			for _, t := range touched {
				c.publish(job.FullName, st, t)
			}
			c.prune(job.FullName, st)
		}
	}
	var total testAgg
	for _, a := range byType {
		total.passed += a.passed
		total.failed += a.failed
		total.skipped += a.skipped
	}
	return total
}

// truncate cuts s to at most n bytes (error messages can be huge).
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}

// resolveNode fills in the agent of a Pipeline build, which has no builtOn. It
// costs a request, so it only happens when the agent label is switched on.
func (c *Collector) resolveNode(ctx context.Context, path string, b *jenkins.Build, stages *jenkins.Stages) {
	if b.NodeKnown || c.cfg.BuildLabels.Agent == "" {
		return
	}
	if stages != nil && stages.Node != "" { // a stage that names its node
		b.Node, b.NodeKnown = stages.Node, true
		return
	}
	node, ok, err := c.cli.NodeFromLog(ctx, path)
	switch {
	case err == nil && ok:
		b.Node, b.NodeKnown = node, true
	case err != nil && !errors.Is(err, jenkins.ErrNotFound):
		c.log.Debug("could not read the agent of a build", "build", path, "err", err)
	}
}
