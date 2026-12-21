package collector

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/fakejenkins"
)

func TestQueueAndExecutorMetrics(t *testing.T) {
	e := newEnv(t, "")
	now := time.Now()
	e.srv.SetQueue([]fakejenkins.QueueItem{
		{Task: "shop-e2e", Since: now.Add(-10 * time.Minute), Buildable: true},
		{Task: "shop-unit", Since: now.Add(-2 * time.Minute), Buildable: true},
		{Task: "shop-it", Since: now.Add(-30 * time.Minute), Blocked: true},
		{Task: "old", Since: now.Add(-3 * time.Hour), Stuck: true},
		{Task: "quiet", Since: now, Buildable: false},
	})
	e.srv.SetNodes([]fakejenkins.Node{
		{Name: "Built-In Node", Executors: 2, Busy: 1},
		{Name: "agent-1", Executors: 4, Busy: 4},
		{Name: "agent-2", Executors: 4, Offline: true},
	})
	c := e.collector(t)
	poll(t, c)

	for state, want := range map[string]float64{"waiting": 2, "blocked": 1, "stuck": 1, "other": 1} {
		if got := sum(t, c, "testops_jenkins_queue_items", map[string]string{"state": state}); got != want {
			t.Errorf("queue %s = %v, want %v", state, got, want)
		}
	}
	// The oldest waiting item is the stuck one (3 h); blocked items do not count.
	if w := sum(t, c, "testops_jenkins_queue_oldest_wait_seconds", nil); w < 3*3600 || w > 3*3600+60 {
		t.Errorf("oldest wait = %v s, want about 3 h", w)
	}
	for state, want := range map[string]float64{"busy": 5, "idle": 1, "offline": 4} {
		if got := sum(t, c, "testops_jenkins_executors", map[string]string{"state": state}); got != want {
			t.Errorf("executors %s = %v, want %v", state, got, want)
		}
	}
	if n := sum(t, c, "testops_jenkins_nodes_offline", nil); n != 1 {
		t.Errorf("offline nodes = %v, want 1", n)
	}
	if v := sum(t, c, "testops_jenkins_node_offline", map[string]string{"node": "agent-2"}); v != 1 {
		t.Errorf("agent-2 offline series = %v, want 1", v)
	}

	// The agent comes back: its series disappears.
	e.srv.SetNodes([]fakejenkins.Node{{Name: "agent-2", Executors: 4}})
	e.srv.SetQueue(nil)
	poll(t, c)
	if n := seriesCount(t, c, "testops_jenkins_node_offline"); n != 0 {
		t.Errorf("offline series after recovery = %d, want 0", n)
	}
	if w := sum(t, c, "testops_jenkins_queue_oldest_wait_seconds", nil); w != 0 {
		t.Errorf("oldest wait with an empty queue = %v, want 0", w)
	}
}

func TestCapacityFailureDoesNotFailThePoll(t *testing.T) {
	e := newEnv(t, "")
	addScenario(e, "shop/e2e", 0, 3)
	target, _ := url.Parse(e.hs.URL)
	proxy := httputil.NewSingleHostReverseProxy(target)
	denied := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/queue/api/json" || r.URL.Path == "/computer/api/json" {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(denied.Close)
	e.cfg.Jenkins.URL = denied.URL
	c := e.collector(t)
	poll(t, c) // must not return an error
	if n := sum(t, c, "testops_exporter_poll_errors_total", map[string]string{"phase": "capacity"}); n != 2 {
		t.Errorf("capacity errors = %v, want 2", n)
	}
	if b := sum(t, c, "testops_builds_total", nil); b != 3 {
		t.Errorf("builds counted = %v, want 3 (the rest of the poll still works)", b)
	}
}

func TestCapacityCanBeDisabled(t *testing.T) {
	e := newEnv(t, "")
	f := false
	e.cfg.Capacity.Enabled = &f
	e.srv.SetNodes([]fakejenkins.Node{{Name: "a", Executors: 1}})
	c := e.collector(t)
	poll(t, c)
	if n := sum(t, c, "testops_jenkins_executors", nil); n != 0 {
		t.Errorf("executors with capacity disabled = %v, want 0", n)
	}
}
