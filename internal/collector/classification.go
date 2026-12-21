package collector

import (
	"strings"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
)

// touchedTest is a tracked test that ran in the build being ingested.
type touchedTest struct {
	key, class, name string
	dims             []string
}

func (c *Collector) classificationOn() bool { return *c.cfg.Tests.Classification.Enabled }

// labelMap turns the custom part of dims into name -> value (empty values dropped).
func (c *Collector) labelMap(dims []string) map[string]string {
	out := map[string]string{}
	for i, name := range c.m.custom {
		if 2+i < len(dims) && dims[2+i] != "" {
			out[name] = dims[2+i]
		}
	}
	return out
}

// publish classifies one test and refreshes its series. A test whose window
// has no failure left is forgotten: it healed completely.
func (c *Collector) publish(job string, js *jobState, t touchedTest) {
	js.mu.RLock()
	th := js.hist[t.key]
	var res classify.Result
	if th != nil {
		res = classify.Classify(th.Out, c.cfg.Tests.Classification.Params())
	}
	js.mu.RUnlock()
	if th == nil {
		return
	}
	if res.Reason == classify.HealedWindow {
		js.mu.Lock()
		delete(js.hist, t.key)
		js.mu.Unlock()
		c.m.dropClassification(job, t.class, t.name)
		return
	}
	c.m.dropClassification(job, t.class, t.name)
	c.m.TestClass.WithLabelValues(join(t.dims, t.class, t.name, string(res.Pattern), string(res.Reason))...).Set(1)
	c.m.TestScore.WithLabelValues(join(t.dims, t.class, t.name)...).Set(res.Score)
	c.m.TestFailing.WithLabelValues(join(t.dims, t.class, t.name)...).Set(float64(res.Stats.FailStreak))
}

// prune forgets tests that stopped appearing in reports (deleted or renamed).
func (c *Collector) prune(job string, js *jobState) {
	window := c.cfg.Tests.Classification.Window
	var gone []string
	js.mu.Lock()
	for key, th := range js.hist {
		if js.reports-th.Seen > window {
			gone = append(gone, key)
			delete(js.hist, key)
		}
	}
	js.mu.Unlock()
	for _, key := range gone {
		class, name := splitTestKey(key)
		c.m.dropClassification(job, class, name)
	}
}

// restoreClassifications republishes the series after a restart, from the
// persisted state, so dashboards do not go blank until each test runs again.
func (c *Collector) restoreClassifications() {
	if !c.classificationOn() {
		return
	}
	c.st.mu.Lock()
	jobs := make(map[string]*jobState, len(c.st.jobs))
	for name, js := range c.st.jobs {
		jobs[name] = js
	}
	c.st.mu.Unlock()
	for job, js := range jobs {
		js.mu.RLock()
		keys := make([]string, 0, len(js.hist))
		for key := range js.hist {
			keys = append(keys, key)
		}
		js.mu.RUnlock()
		for _, key := range keys {
			js.mu.RLock()
			th := js.hist[key]
			dims := []string{job, th.Type}
			for _, name := range c.m.custom {
				dims = append(dims, th.Labels[name])
			}
			js.mu.RUnlock()
			class, name := splitTestKey(key)
			c.publish(job, js, touchedTest{key: key, class: class, name: name, dims: dims})
		}
	}
}

func splitTestKey(key string) (class, name string) {
	class, name, _ = strings.Cut(key, keySep)
	return class, name
}

// dropClassification removes the classification series of one test.
func (m *Metrics) dropClassification(job, class, name string) {
	l := prometheus.Labels{"jenkins_job": job, "class": class, "test": name}
	m.TestClass.DeletePartialMatch(l)
	m.TestScore.DeletePartialMatch(l)
	m.TestFailing.DeletePartialMatch(l)
}
