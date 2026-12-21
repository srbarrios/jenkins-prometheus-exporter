package collector

import (
	"context"
	"time"

	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

// collectCapacity refreshes the queue and executor gauges. They are optional
// (they need Overall/Read), so a failure is counted and logged but does not
// mark the whole poll as failed.
func (c *Collector) collectCapacity(ctx context.Context) {
	if !*c.cfg.Capacity.Enabled {
		return
	}
	if items, err := c.cli.Queue(ctx); err != nil {
		c.m.PollErrors.WithLabelValues("capacity").Inc()
		c.log.Warn("reading the Jenkins queue failed", "err", err)
	} else {
		c.publishQueue(items, time.Now())
	}
	if nodes, err := c.cli.Nodes(ctx); err != nil {
		c.m.PollErrors.WithLabelValues("capacity").Inc()
		c.log.Warn("reading the Jenkins nodes failed", "err", err)
	} else {
		c.publishNodes(nodes)
	}
}

func (c *Collector) publishQueue(items []jenkins.QueueItem, now time.Time) {
	count := map[string]float64{"waiting": 0, "blocked": 0, "stuck": 0, "other": 0}
	var oldest time.Duration
	for _, it := range items {
		switch {
		case it.Stuck:
			count["stuck"]++
		case it.Blocked:
			count["blocked"]++
		case it.Buildable:
			count["waiting"]++
		default:
			count["other"]++
		}
		if (it.Buildable || it.Stuck) && !it.Blocked {
			if w := now.Sub(it.Since); w > oldest {
				oldest = w
			}
		}
	}
	for state, n := range count {
		c.m.QueueItems.WithLabelValues(state).Set(n)
	}
	c.m.QueueOldestWait.Set(oldest.Seconds())
}

func (c *Collector) publishNodes(nodes []jenkins.Node) {
	var busy, idle, offline, down float64
	c.m.NodeOffline.Reset()
	for _, n := range nodes {
		if n.Offline {
			offline += float64(n.Executors)
			down++
			c.m.NodeOffline.WithLabelValues(n.Name).Set(1)
			continue
		}
		busy += float64(n.Busy)
		if free := n.Executors - n.Busy; free > 0 {
			idle += float64(free)
		}
	}
	c.m.Executors.WithLabelValues("busy").Set(busy)
	c.m.Executors.WithLabelValues("idle").Set(idle)
	c.m.Executors.WithLabelValues("offline").Set(offline)
	c.m.NodesOffline.Set(down)
}
