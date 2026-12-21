package fakejenkins

import (
	"fmt"
	"math"
	"math/rand"
	"time"
)

// Demo fills a Server with a believable QE landscape: several test types,
// flaky tests, regressions that stay broken for a while, slow tests, several
// product versions and environments. It is deterministic for a given seed.
type Demo struct {
	srv  *Server
	rnd  *rand.Rand
	jobs []*demoJob
	rev  int
}

type demoTest struct {
	class, name string
	base        float64 // typical duration in seconds
	flakyP      float64 // independent failure probability per run
	brokenLeft  int     // builds the test keeps failing (regression)
	// quarantined tests fail in every build but, as with a pipeline that sets
	// skipMarkingBuildUnstable, they do not change the result of the build.
	quarantined bool
	// infraProne tests fail mostly with timeouts and refused connections:
	// the verdict becomes environmental although they flip.
	infraProne bool
}

// failureMessage is the error a failing test reports in the demo.
func (d *Demo) failureMessage(t *demoTest) string {
	pick := func(m []string) string { return m[d.rnd.Intn(len(m))] }
	switch {
	case t.quarantined:
		return "java.net.ConnectException: Connection refused: legacy-export:8443"
	case t.infraProne:
		return pick([]string{"java.net.SocketTimeoutException: Read timed out", "org.apache.http.NoHttpResponseException: payments:8080 failed to respond: Connection reset by peer", "Timed out waiting for the service to be ready"})
	case t.brokenLeft > 0:
		return "org.opentest4j.AssertionFailedError: expected: <200> but was: <500>"
	}
	return pick([]string{"org.openqa.selenium.NoSuchElementException: no such element: #checkout", "AssertionError: expected 3 items but was 2",
		"org.openqa.selenium.NoSuchElementException: no such element: .total", "java.net.SocketTimeoutException: Read timed out"})
}

type demoJob struct {
	name     string
	tests    []*demoTest
	stages   []string // stage names; the one containing "Test" runs the tests
	stageSec []float64
	versions []string
	envs     []string
	browsers []string
	builds   int
	revision string
}

// NewDemo registers the demo jobs in srv.
func NewDemo(srv *Server, seed int64) *Demo {
	d := &Demo{srv: srv, rnd: rand.New(rand.NewSource(seed))}
	d.add("shop/unit/main", "com.shop.unit", []string{"Cart", "Pricing", "Inventory", "Coupons", "Tax", "Shipping", "Search", "Auth"}, 10, 0.2,
		[]string{"Checkout", "Compile", "Unit tests", "Publish reports"}, []float64{6, 70, 120, 8}, []string{"5.0.0", "5.0.1", "5.1.0"}, []string{"ci"}, nil)
	d.add("shop/integration/main", "com.shop.integration", []string{"OrderApi", "PaymentGateway", "StockSync", "Notifications", "Reports"}, 8, 1.5,
		[]string{"Checkout", "Build", "Start services", "Integration tests", "Teardown"}, []float64{6, 90, 75, 400, 20}, []string{"5.0.1", "5.1.0"}, []string{"ci", "staging"}, nil)
	d.add("shop/e2e/nightly", "e2e.web", []string{"Login", "Checkout", "Search", "Wishlist", "Profile", "Returns"}, 5, 8,
		[]string{"Checkout", "Provision environment", "E2E tests", "Collect artifacts", "Teardown"}, []float64{6, 240, 1500, 60, 45}, []string{"5.0.1", "5.1.0", "5.2.0-rc1"}, []string{"staging", "qa"}, []string{"chromium", "firefox"})
	d.add("platform/api-contract/main", "contract.v2", []string{"Orders", "Customers", "Catalog", "Billing"}, 6, 0.4,
		[]string{"Checkout", "Build", "Contract tests"}, []float64{5, 45, 60}, []string{"2.3.0", "2.4.0"}, []string{"ci"}, nil)
	// A known-broken test kept in the suites of two jobs: it always fails.
	for _, j := range d.jobs[1:3] {
		j.tests = append(j.tests, &demoTest{class: j.tests[0].class[:len(j.tests[0].class)-len("Test")] + "LegacyTest", name: "testLegacyExport", base: 3, quarantined: true})
	}
	return d
}

func (d *Demo) add(name, pkg string, areas []string, perArea int, baseSec float64, stages []string, stageSec []float64, versions, envs, browsers []string) {
	j := &demoJob{name: name, stages: stages, stageSec: stageSec, versions: versions, envs: envs, browsers: browsers}
	for _, a := range areas {
		for i := 1; i <= perArea; i++ {
			t := &demoTest{class: fmt.Sprintf("%s.%sTest", pkg, a), name: fmt.Sprintf("test%s%02d", a, i), base: baseSec * (0.3 + d.rnd.Float64())}
			j.tests = append(j.tests, t)
		}
	}
	// A handful of notorious tests.
	for i := 0; i < 2; i++ {
		d.pick(j).flakyP = 0.04 + d.rnd.Float64()*0.12
	}
	d.pick(j).infraProne = true
	for _, t := range j.tests {
		if t.infraProne {
			t.flakyP = 0.25
		}
	}
	d.pick(j).base *= 12 // the slow one
	d.pick(j).base *= 6
	d.jobs = append(d.jobs, j)
	d.srv.AddJob(name)
}

func (d *Demo) pick(j *demoJob) *demoTest { return j.tests[d.rnd.Intn(len(j.tests))] }

// Seed creates history builds ending now, spaced by step.
func (d *Demo) Seed(history int, step time.Duration) {
	start := time.Now().Add(-time.Duration(history) * step)
	for i := 0; i < history; i++ {
		d.Tick(start.Add(time.Duration(i) * step))
	}
}

// Tick adds one new completed build to every job.
func (d *Demo) Tick(at time.Time) {
	for _, j := range d.jobs {
		d.build(j, at)
	}
	d.capacity(at)
}

// capacity simulates a small Jenkins: three nodes, a queue that grows when
// the executors are all busy, and an agent that is sometimes offline.
func (d *Demo) cause() string {
	return []string{
		"hudson.triggers.TimerTrigger$TimerTriggerCause",
		"hudson.triggers.SCMTrigger$SCMTriggerCause", "hudson.triggers.SCMTrigger$SCMTriggerCause",
		"hudson.model.Cause$UserIdCause", "hudson.model.Cause$UpstreamCause",
	}[d.rnd.Intn(5)]
}

func (d *Demo) agent() string {
	return []string{"", "agent-1", "agent-1", "agent-2"}[d.rnd.Intn(4)]
}

func (d *Demo) capacity(at time.Time) {
	agent2Offline := d.rnd.Float64() < 0.2
	nodes := []Node{
		{Name: "Built-In Node", Executors: 2, Busy: d.rnd.Intn(3)},
		{Name: "agent-1", Executors: 4, Busy: d.rnd.Intn(5)},
		{Name: "agent-2", Executors: 4, Busy: d.rnd.Intn(5), Offline: agent2Offline},
	}
	free := 0
	for _, n := range nodes {
		if !n.Offline {
			free += n.Executors - n.Busy
		}
	}
	var queue []QueueItem
	if free <= 4 {
		for i, n := 0, 1+d.rnd.Intn(5); i < n; i++ {
			queue = append(queue, QueueItem{Task: d.jobs[d.rnd.Intn(len(d.jobs))].name, Buildable: true,
				Since: at.Add(-time.Duration(1+d.rnd.Intn(25)) * time.Minute)})
		}
	}
	d.srv.SetNodes(nodes)
	d.srv.SetQueue(queue)
}

func (d *Demo) lognorm(mean float64) float64 {
	return mean * math.Exp(d.rnd.NormFloat64()*0.25-0.03)
}

func (d *Demo) build(j *demoJob, at time.Time) {
	j.builds++
	// New code every third build; the rest are re-runs of the same revision,
	// which is where flaky tests betray themselves.
	if j.revision == "" || j.builds%3 == 1 {
		d.rev++
		j.revision = fmt.Sprintf("%040x", d.rev*2654435761)
	}
	params := map[string]string{
		"VERSION":     j.versions[(j.builds/6)%len(j.versions)],
		"ENVIRONMENT": j.envs[d.rnd.Intn(len(j.envs))],
	}
	if len(j.browsers) > 0 {
		params["BROWSER"] = j.browsers[d.rnd.Intn(len(j.browsers))]
	}

	// Occasionally a regression is introduced and stays for some builds.
	if d.rnd.Float64() < 0.04 {
		t := d.pick(j)
		t.brokenLeft = 2 + d.rnd.Intn(4)
	}

	b := Build{Timestamp: at, Params: params, Revision: j.revision, Node: d.agent(), Cause: d.cause(), Queue: time.Duration(d.lognorm(8)*1000) * time.Millisecond}
	infraFailure := d.rnd.Float64() < 0.04
	var total time.Duration
	failed := 0
	for si, name := range j.stages {
		dur := time.Duration(d.lognorm(j.stageSec[si])*1000) * time.Millisecond
		status := "SUCCESS"
		isTests := containsTest(name)
		if infraFailure && si == 1 {
			status = "FAILED"
			b.Stages = append(b.Stages, Stage{Name: name, Status: status, Duration: dur / 3})
			total += dur / 3
			break
		}
		if isTests {
			for _, t := range j.tests {
				c := Case{ClassName: t.class, Name: t.name, Status: "PASSED", Duration: d.lognorm(t.base)}
				if t.quarantined {
					c.Status = "FAILED"
					c.ErrorDetails = d.failureMessage(t)
				} else if t.brokenLeft > 0 || d.rnd.Float64() < t.flakyP {
					c.Status = "FAILED"
					c.ErrorDetails = d.failureMessage(t)
					failed++
				} else if d.rnd.Float64() < 0.004 {
					c.Status, c.Skipped = "SKIPPED", true
				}
				b.Cases = append(b.Cases, c)
			}
			if failed > 0 {
				status = "UNSTABLE"
			}
		}
		b.Stages = append(b.Stages, Stage{Name: name, Status: status, Duration: dur})
		total += dur
	}
	for _, t := range j.tests {
		if t.brokenLeft > 0 {
			t.brokenLeft--
		}
	}
	switch {
	case infraFailure:
		b.Result, b.NoTests = "FAILURE", true
	case failed > 0:
		b.Result = "UNSTABLE"
	default:
		b.Result = "SUCCESS"
	}
	b.Duration = total + b.Queue
	d.srv.AddBuild(j.name, b)
}

func containsTest(s string) bool {
	for i := 0; i+4 <= len(s); i++ {
		if s[i:i+4] == "Test" || s[i:i+4] == "test" {
			return true
		}
	}
	return false
}
