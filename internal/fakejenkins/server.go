// Package fakejenkins is a tiny in-memory imitation of the Jenkins JSON API.
// It serves exactly the endpoints the exporter reads, which makes it useful
// for unit tests and for a self-contained demo (docker compose up).
package fakejenkins

import (
	"encoding/json"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Case is a JUnit test case.
type Case struct {
	ClassName string  `json:"className"`
	Name      string  `json:"name"`
	Status    string  `json:"status"` // PASSED, FAILED, SKIPPED, REGRESSION, FIXED
	Duration  float64 `json:"duration"`
	Skipped   bool    `json:"skipped"`
	// ErrorDetails is the failure message.
	ErrorDetails string `json:"errorDetails,omitempty"`
}

// Stage is a pipeline stage.
type Stage struct {
	Name     string
	Status   string // SUCCESS, FAILED, UNSTABLE, ...
	Duration time.Duration
}

// Build is one build of a job.
type Build struct {
	Number    int
	Result    string
	Timestamp time.Time
	Duration  time.Duration
	Building  bool
	Params    map[string]string
	Revision  string
	Cases     []Case
	NoTests   bool // testReport answers 404
	Stages    []Stage
	NoStages  bool // wfapi answers 404
	Queue     time.Duration
	Node      string // agent that ran it ("" = built-in node)
	Freestyle bool   // report the node as builtOn (freestyle); Pipeline builds only show it in the stages (execNode)
	Cause     string // Jenkins cause class, e.g. "hudson.triggers.TimerTrigger$TimerTriggerCause"
}

// QueueItem is a build waiting in the queue.
type QueueItem struct {
	Task      string
	Since     time.Time
	Buildable bool
	Blocked   bool
	Stuck     bool
}

// Node is an agent with executors.
type Node struct {
	Name      string
	Offline   bool
	Executors int
	Busy      int
}

// Server implements http.Handler.
type Server struct {
	mu   sync.RWMutex
	jobs map[string][]*Build // full name -> builds, oldest first

	queue []QueueItem
	nodes []Node

	// If set, requests must carry these basic-auth credentials.
	User, Token string
}

// New creates an empty server.
func New() *Server { return &Server{jobs: map[string][]*Build{}} }

// AddJob registers an empty job ("folder/job").
func (s *Server) AddJob(full string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[full]; !ok {
		s.jobs[full] = nil
	}
}

// AddBuild appends a build and assigns its number.
func (s *Server) AddBuild(full string, b Build) *Build {
	s.mu.Lock()
	defer s.mu.Unlock()
	b.Number = len(s.jobs[full]) + 1
	if b.Timestamp.IsZero() {
		b.Timestamp = time.Now()
	}
	nb := b
	s.jobs[full] = append(s.jobs[full], &nb)
	return &nb
}

// SetQueue replaces the build queue.
func (s *Server) SetQueue(items []QueueItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append([]QueueItem(nil), items...)
}

// SetNodes replaces the list of agents.
func (s *Server) SetNodes(nodes []Node) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nodes = append([]Node(nil), nodes...)
}

// Jobs returns the registered job names, sorted.
func (s *Server) Jobs() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, 0, len(s.jobs))
	for k := range s.jobs {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var limitRe = regexp.MustCompile(`\{0,(\d+)\}`)

type m = map[string]any

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.User != "" {
		u, p, ok := r.BasicAuth()
		if !ok || u != s.User || p != s.Token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	var names []string
	i := 0
	for i+1 < len(parts) && parts[i] == "job" {
		names = append(names, parts[i+1])
		i += 2
	}
	rest := strings.Join(parts[i:], "/")
	full := strings.Join(names, "/")

	s.mu.RLock()
	defer s.mu.RUnlock()

	switch {
	case full == "" && rest == "queue/api/json":
		items := []m{}
		for _, q := range s.queue {
			items = append(items, m{"task": m{"name": q.Task}, "inQueueSince": q.Since.UnixMilli(), "buildable": q.Buildable, "blocked": q.Blocked, "stuck": q.Stuck})
		}
		writeJSON(w, m{"items": items})
	case full == "" && rest == "computer/api/json":
		cps := []m{}
		for _, n := range s.nodes {
			ex := []m{}
			for i := 0; i < n.Executors && !n.Offline; i++ {
				ex = append(ex, m{"idle": i >= n.Busy})
			}
			cps = append(cps, m{"displayName": n.Name, "offline": n.Offline, "numExecutors": n.Executors, "executors": ex})
		}
		writeJSON(w, m{"computer": cps})
	case rest == "api/json":
		if builds, ok := s.jobs[full]; ok {
			s.writeJob(w, r, builds)
			return
		}
		s.writeFolder(w, full)
	default:
		bits := strings.SplitN(rest, "/", 2)
		n, err := strconv.Atoi(bits[0])
		builds, ok := s.jobs[full]
		if err != nil || !ok || len(bits) < 2 {
			http.NotFound(w, r)
			return
		}
		var b *Build
		for _, x := range builds {
			if x.Number == n {
				b = x
			}
		}
		if b == nil {
			http.NotFound(w, r)
			return
		}
		switch bits[1] {
		case "testReport/api/json":
			if b.NoTests {
				http.NotFound(w, r)
				return
			}
			writeJSON(w, m{"suites": []m{{"cases": b.Cases}}})
		case "consoleText":
			node := b.Node
			if node == "" {
				node = "Jenkins"
			}
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("Started by user admin\n[Pipeline] Start of Pipeline\n[Pipeline] node\nRunning on " + node + " in /var/jenkins_home/workspace/" + full + "\n[Pipeline] {\n"))
		case "wfapi/describe":
			if b.NoStages {
				http.NotFound(w, r)
				return
			}
			st := make([]m, 0, len(b.Stages))
			for _, x := range b.Stages {
				st = append(st, m{"name": x.Name, "status": x.Status, "durationMillis": x.Duration.Milliseconds(), "pauseDurationMillis": 0, "execNode": ""})
			}
			writeJSON(w, m{"queueDurationMillis": b.Queue.Milliseconds(), "stages": st})
		default:
			http.NotFound(w, r)
		}
	}
}

func (s *Server) writeJob(w http.ResponseWriter, r *http.Request, builds []*Build) {
	limit := len(builds)
	if mm := limitRe.FindStringSubmatch(r.URL.Query().Get("tree")); mm != nil {
		if n, _ := strconv.Atoi(mm[1]); n < limit {
			limit = n
		}
	}
	out := []m{}
	for i := len(builds) - 1; i >= 0 && len(out) < limit; i-- {
		b := builds[i]
		params := []m{}
		for k, v := range b.Params {
			params = append(params, m{"name": k, "value": v})
		}
		sort.Slice(params, func(a, c int) bool { return params[a]["name"].(string) < params[c]["name"].(string) })
		actions := []m{{"_class": "hudson.model.ParametersAction", "parameters": params}}
		if b.Revision != "" {
			actions = append(actions, m{"_class": "hudson.plugins.git.util.BuildData", "lastBuiltRevision": m{"SHA1": b.Revision}})
		}
		if b.Cause != "" {
			actions = append(actions, m{"_class": "hudson.model.CauseAction", "causes": []m{{"_class": b.Cause}}})
		}
		var result any
		if !b.Building && b.Result != "" {
			result = b.Result
		}
		item := m{"number": b.Number, "result": result, "timestamp": b.Timestamp.UnixMilli(),
			"duration": b.Duration.Milliseconds(), "building": b.Building, "actions": actions}
		if b.Freestyle {
			item["builtOn"] = b.Node
		}
		out = append(out, item)
	}
	writeJSON(w, m{"builds": out})
}

func (s *Server) writeFolder(w http.ResponseWriter, prefix string) {
	seen := map[string]bool{}
	var items []m
	for full := range s.jobs {
		rel := full
		if prefix != "" {
			if !strings.HasPrefix(full, prefix+"/") {
				continue
			}
			rel = strings.TrimPrefix(full, prefix+"/")
		}
		seg := strings.SplitN(rel, "/", 2)[0]
		if seen[seg] {
			continue
		}
		seen[seg] = true
		child := seg
		if prefix != "" {
			child = prefix + "/" + seg
		}
		class := "org.jenkinsci.plugins.workflow.job.WorkflowJob"
		if _, leaf := s.jobs[child]; !leaf {
			class = "com.cloudbees.hudson.plugins.folder.Folder"
		}
		items = append(items, m{"_class": class, "name": seg, "fullName": child})
	}
	sort.Slice(items, func(a, b int) bool { return items[a]["fullName"].(string) < items[b]["fullName"].(string) })
	if items == nil {
		items = []m{}
	}
	writeJSON(w, m{"jobs": items})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
