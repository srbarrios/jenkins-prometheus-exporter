// Package jenkins is a minimal read-only client for the Jenkins JSON API.
//
// It only uses endpoints available in a stock Jenkins plus the widely
// installed JUnit and Pipeline Stage View plugins:
//
//	{job}/api/json                  builds, parameters, SCM revision
//	{build}/testReport/api/json     JUnit/xUnit results (JUnit plugin)
//	{build}/wfapi/describe          pipeline stages (Pipeline Stage View)
//	queue/api/json                  build queue
//	computer/api/json               agents and executors
package jenkins

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
)

// ErrNotFound is returned when an endpoint answers 404 (e.g. a build without
// test results or without the Stage View plugin).
var ErrNotFound = errors.New("jenkins: not found")

// Options configure the client.
type Options struct {
	BaseURL            string
	User, Token        string
	Timeout            time.Duration
	InsecureSkipVerify bool
	CAFile             string
	UserAgent          string
}

// Client talks to a Jenkins controller.
type Client struct {
	base *url.URL
	user string
	tok  string
	ua   string
	hc   *http.Client
}

// New creates a client.
func New(o Options) (*Client, error) {
	u, err := url.Parse(strings.TrimRight(o.BaseURL, "/"))
	if err != nil || u.Scheme == "" || u.Host == "" {
		return nil, fmt.Errorf("invalid jenkins url %q", o.BaseURL)
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: o.InsecureSkipVerify} //nolint:gosec // explicit opt-in
	if o.CAFile != "" {
		pem, err := os.ReadFile(o.CAFile)
		if err != nil {
			return nil, fmt.Errorf("read ca_file: %w", err)
		}
		pool, _ := x509.SystemCertPool()
		if pool == nil {
			pool = x509.NewCertPool()
		}
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca_file contains no valid certificates")
		}
		tlsCfg.RootCAs = pool
	}
	to := o.Timeout
	if to <= 0 {
		to = 30 * time.Second
	}
	ua := o.UserAgent
	if ua == "" {
		ua = "jenkins-testops-exporter"
	}
	return &Client{
		base: u, user: o.User, tok: o.Token, ua: ua,
		hc: &http.Client{Timeout: to, Transport: &http.Transport{
			TLSClientConfig:     tlsCfg,
			MaxIdleConnsPerHost: 8,
			Proxy:               http.ProxyFromEnvironment,
		}},
	}, nil
}

// JobPath converts a full job name ("folder/job/branch") into its URL path.
func JobPath(fullName string) string {
	parts := strings.Split(strings.Trim(fullName, "/"), "/")
	var b strings.Builder
	for _, p := range parts {
		b.WriteString("/job/")
		b.WriteString(url.PathEscape(p))
	}
	return b.String()
}

func (c *Client) getJSON(ctx context.Context, path string, query url.Values, out any) error {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + path
	u.RawQuery = query.Encode()
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Duration(attempt) * 500 * time.Millisecond):
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", c.ua)
		req.Header.Set("Accept", "application/json")
		if c.user != "" {
			req.SetBasicAuth(c.user, c.tok)
		}
		resp, err := c.hc.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rerr := func() ([]byte, error) {
			defer resp.Body.Close()
			return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
		}()
		switch {
		case resp.StatusCode == http.StatusNotFound:
			return ErrNotFound
		case resp.StatusCode >= 500:
			lastErr = fmt.Errorf("GET %s: %s", u.Path, resp.Status)
			continue
		case resp.StatusCode >= 400:
			return fmt.Errorf("GET %s: %s", u.Path, resp.Status)
		}
		if rerr != nil {
			lastErr = rerr
			continue
		}
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("GET %s: decode: %w", u.Path, err)
		}
		return nil
	}
	return lastErr
}

// ---------------------------------------------------------------- discovery

// Job is a leaf job (something that has builds).
type Job struct {
	FullName string
	Path     string // URL path, e.g. /job/folder/job/name
}

var containerClass = regexp.MustCompile(`(?i)folder|multibranch|organization`)

type jobItem struct {
	Class    string `json:"_class"`
	Name     string `json:"name"`
	FullName string `json:"fullName"`
}

// ListJobs walks the Jenkins tree and returns every leaf job.
func (c *Client) ListJobs(ctx context.Context) ([]Job, error) {
	var out []Job
	var walk func(path string, depth int) error
	walk = func(path string, depth int) error {
		var resp struct {
			Jobs []jobItem `json:"jobs"`
		}
		q := url.Values{"tree": {"jobs[name,fullName,_class]"}}
		if err := c.getJSON(ctx, path+"/api/json", q, &resp); err != nil {
			return err
		}
		for _, it := range resp.Jobs {
			full := it.FullName
			if full == "" {
				full = it.Name
			}
			p := JobPath(full)
			if containerClass.MatchString(it.Class) && depth < 8 {
				if err := walk(p, depth+1); err != nil {
					return err
				}
				continue
			}
			out = append(out, Job{FullName: full, Path: p})
		}
		return nil
	}
	if err := walk("", 0); err != nil {
		return nil, err
	}
	return out, nil
}

// ------------------------------------------------------------------- builds

// Build is the subset of a Jenkins build the exporter needs.
type Build struct {
	Number    int
	Result    string // SUCCESS, UNSTABLE, FAILURE, ABORTED, NOT_BUILT ("" while running)
	Timestamp time.Time
	Duration  time.Duration
	Building  bool
	Params    map[string]string
	Revision  string // SCM revision (git SHA), if reported
	Node      string // agent that ran the build ("" for the built-in node)
	NodeKnown bool   // false for Pipeline builds until their log is read (they have no builtOn)
	Cause     string // why it started: timer, scm, user, upstream, replay, remote or other
}

// Build causes (bounded on purpose: they become a label).
const (
	CauseTimer    = "timer"
	CauseSCM      = "scm"
	CauseUser     = "user"
	CauseUpstream = "upstream"
	CauseReplay   = "replay"
	CauseRemote   = "remote"
	CauseOther    = "other"
)

type causeJSON struct {
	Class string `json:"_class"`
}

// causeOf reduces the Jenkins causes of a build to one bounded value. The most
// specific trigger wins: a build started by a person beats the SCM poll that
// may also be listed.
func causeOf(causes []causeJSON) string {
	rank := map[string]int{CauseUser: 6, CauseReplay: 5, CauseUpstream: 4, CauseTimer: 3, CauseSCM: 2, CauseRemote: 1}
	best := ""
	for _, c := range causes {
		k := ""
		cl := strings.ToLower(c.Class)
		switch {
		case strings.Contains(cl, "useridcause") || strings.Contains(cl, "usercause"):
			k = CauseUser
		case strings.Contains(cl, "replaycause"):
			k = CauseReplay
		case strings.Contains(cl, "upstreamcause"):
			k = CauseUpstream
		case strings.Contains(cl, "timertrigger"):
			k = CauseTimer
		case strings.Contains(cl, "scmtrigger") || strings.Contains(cl, "githubpush") || strings.Contains(cl, "branchevent") ||
			strings.Contains(cl, "gitlab") || strings.Contains(cl, "bitbucket") || strings.Contains(cl, "pushcause"):
			k = CauseSCM
		case strings.Contains(cl, "remotecause"):
			k = CauseRemote
		}
		if k != "" && rank[k] > rank[best] {
			best = k
		}
	}
	if best == "" {
		return CauseOther
	}
	return best
}

type buildJSON struct {
	Number    int     `json:"number"`
	Result    string  `json:"result"`
	Timestamp int64   `json:"timestamp"`
	Duration  int64   `json:"duration"`
	Building  bool    `json:"building"`
	BuiltOn   *string `json:"builtOn"` // only freestyle builds have it
	Actions   []struct {
		Parameters []struct {
			Name  string `json:"name"`
			Value any    `json:"value"`
		} `json:"parameters"`
		LastBuiltRevision *struct {
			SHA1 string `json:"SHA1"`
		} `json:"lastBuiltRevision"`
		Causes []causeJSON `json:"causes"`
	} `json:"actions"`
}

// Builds returns up to n most recent builds of a job, newest first.
func (c *Client) Builds(ctx context.Context, jobPath string, n int) ([]Build, error) {
	var resp struct {
		Builds []buildJSON `json:"builds"`
	}
	tree := fmt.Sprintf("builds[number,result,timestamp,duration,building,builtOn,actions[parameters[name,value],lastBuiltRevision[SHA1],causes[_class]]]{0,%d}", n)
	if err := c.getJSON(ctx, jobPath+"/api/json", url.Values{"tree": {tree}}, &resp); err != nil {
		return nil, err
	}
	out := make([]Build, 0, len(resp.Builds))
	for _, b := range resp.Builds {
		nb := Build{
			Number:    b.Number,
			Result:    b.Result,
			Timestamp: time.UnixMilli(b.Timestamp),
			Duration:  time.Duration(b.Duration) * time.Millisecond,
			Building:  b.Building,
			Params:    map[string]string{},
		}
		if b.BuiltOn != nil {
			nb.Node, nb.NodeKnown = *b.BuiltOn, true
		}
		var causes []causeJSON
		for _, a := range b.Actions {
			causes = append(causes, a.Causes...)
			for _, p := range a.Parameters {
				if p.Name != "" && p.Value != nil {
					nb.Params[p.Name] = fmt.Sprint(p.Value)
				}
			}
			if a.LastBuiltRevision != nil && a.LastBuiltRevision.SHA1 != "" && nb.Revision == "" {
				nb.Revision = a.LastBuiltRevision.SHA1
			}
		}
		nb.Cause = causeOf(causes)
		out = append(out, nb)
	}
	return out, nil
}

// -------------------------------------------------------------- test report

// TestCase is a single JUnit test case.
type TestCase struct {
	ClassName string  `json:"className"`
	Name      string  `json:"name"`
	Status    string  `json:"status"` // PASSED, SKIPPED, FIXED, FAILED, REGRESSION
	Duration  float64 `json:"duration"`
	Skipped   bool    `json:"skipped"`
	// ErrorDetails is the failure message of a failed case (empty otherwise).
	ErrorDetails string `json:"errorDetails"`
}

// Passed reports whether the case counts as a pass.
func (t TestCase) Passed() bool { return t.Status == "PASSED" || t.Status == "FIXED" }

// IsSkipped reports whether the case was skipped.
func (t TestCase) IsSkipped() bool { return t.Skipped || t.Status == "SKIPPED" }

// Failed reports whether the case failed.
func (t TestCase) Failed() bool { return t.Status == "FAILED" || t.Status == "REGRESSION" }

// TestReport is the flattened test result of a build.
type TestReport struct {
	Cases []TestCase
}

type testReportJSON struct {
	Suites []struct {
		Cases []TestCase `json:"cases"`
	} `json:"suites"`
	ChildReports []struct {
		Result testReportJSON `json:"result"`
	} `json:"childReports"`
}

func (r testReportJSON) flatten(into *[]TestCase) {
	for _, s := range r.Suites {
		*into = append(*into, s.Cases...)
	}
	for _, c := range r.ChildReports {
		c.Result.flatten(into)
	}
}

// TestReport fetches the JUnit results of a build. ErrNotFound if none.
func (c *Client) TestReport(ctx context.Context, buildPath string) (*TestReport, error) {
	var raw testReportJSON
	cases := "cases[className,name,status,duration,skipped,errorDetails]"
	suites := "suites[" + cases + "]"
	tree := suites + ",childReports[result[" + suites + "]]"
	if err := c.getJSON(ctx, buildPath+"/testReport/api/json", url.Values{"tree": {tree}}, &raw); err != nil {
		return nil, err
	}
	var tr TestReport
	raw.flatten(&tr.Cases)
	return &tr, nil
}

// ------------------------------------------------------------------- stages

// Stage is a pipeline stage of a build.
type Stage struct {
	Name     string
	Status   string // SUCCESS, FAILED, UNSTABLE, ABORTED, NOT_EXECUTED, IN_PROGRESS, ...
	Duration time.Duration
}

// Stages holds the pipeline description of a build.
type Stages struct {
	Stages []Stage
	Queue  time.Duration

	// Node is the agent of the first stage that reports one ("" = built-in
	// node). NodeKnown is false when no stage says where it ran.
	Node      string
	NodeKnown bool
}

// Stages fetches the pipeline stages of a build. ErrNotFound if the job is
// not a pipeline or the Stage View plugin is missing.
func (c *Client) Stages(ctx context.Context, buildPath string) (*Stages, error) {
	var raw struct {
		QueueDurationMillis int64 `json:"queueDurationMillis"`
		Stages              []struct {
			Name           string  `json:"name"`
			Status         string  `json:"status"`
			DurationMillis int64   `json:"durationMillis"`
			PauseMillis    int64   `json:"pauseDurationMillis"`
			ExecNode       *string `json:"execNode"`
		} `json:"stages"`
	}
	if err := c.getJSON(ctx, buildPath+"/wfapi/describe", nil, &raw); err != nil {
		return nil, err
	}
	out := &Stages{Queue: time.Duration(raw.QueueDurationMillis) * time.Millisecond}
	for _, s := range raw.Stages {
		d := s.DurationMillis - s.PauseMillis // exclude time waiting for human input
		if d < 0 {
			d = 0
		}
		if s.ExecNode != nil && (!out.NodeKnown || (out.Node == "" && *s.ExecNode != "")) {
			out.Node, out.NodeKnown = *s.ExecNode, true
		}
		out.Stages = append(out.Stages, Stage{Name: s.Name, Status: s.Status, Duration: time.Duration(d) * time.Millisecond})
	}
	return out, nil
}

// ----------------------------------------------------------------- capacity

// QueueItem is a build waiting in the Jenkins queue.
type QueueItem struct {
	Task      string
	Since     time.Time
	Buildable bool // waiting for a free executor
	Blocked   bool
	Stuck     bool
}

// Queue returns the items waiting in the build queue.
func (c *Client) Queue(ctx context.Context) ([]QueueItem, error) {
	var raw struct {
		Items []struct {
			Task struct {
				Name string `json:"name"`
			} `json:"task"`
			InQueueSince int64 `json:"inQueueSince"`
			Buildable    bool  `json:"buildable"`
			Blocked      bool  `json:"blocked"`
			Stuck        bool  `json:"stuck"`
		} `json:"items"`
	}
	tree := "items[task[name],inQueueSince,buildable,blocked,stuck]"
	if err := c.getJSON(ctx, "/queue/api/json", url.Values{"tree": {tree}}, &raw); err != nil {
		return nil, err
	}
	out := make([]QueueItem, 0, len(raw.Items))
	for _, it := range raw.Items {
		out = append(out, QueueItem{Task: it.Task.Name, Since: time.UnixMilli(it.InQueueSince),
			Buildable: it.Buildable, Blocked: it.Blocked, Stuck: it.Stuck})
	}
	return out, nil
}

// Node is an agent (or the built-in node) with its executors.
type Node struct {
	Name      string
	Offline   bool
	Executors int // configured executors
	Busy      int // executors running something right now
}

// Nodes returns every agent and how many executors are busy.
func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var raw struct {
		Computers []struct {
			DisplayName string `json:"displayName"`
			Offline     bool   `json:"offline"`
			NumExec     int    `json:"numExecutors"`
			Executors   []struct {
				Idle bool `json:"idle"`
			} `json:"executors"`
		} `json:"computer"`
	}
	tree := "computer[displayName,offline,numExecutors,executors[idle]]"
	if err := c.getJSON(ctx, "/computer/api/json", url.Values{"tree": {tree}}, &raw); err != nil {
		return nil, err
	}
	out := make([]Node, 0, len(raw.Computers))
	for _, cp := range raw.Computers {
		n := Node{Name: cp.DisplayName, Offline: cp.Offline, Executors: cp.NumExec}
		for _, e := range cp.Executors {
			if !e.Idle {
				n.Busy++
			}
		}
		out = append(out, n)
	}
	return out, nil
}

// ------------------------------------------------------------- agent of a run

var runningOn = regexp.MustCompile(`Running on (\S+) in `)

// BuiltInName is how Jenkins prints the controller in the log of a Pipeline.
const BuiltInName = "Jenkins"

// NodeFromLog finds the agent a Pipeline build ran on from the first "Running
// on <agent> in <workspace>" line of its console log. Pipeline builds have no
// builtOn, and the execNode of the stage view is empty for declarative
// pipelines, so the log is the only place that always says it. Only the start
// of the log is read. The built-in node is returned as "".
func (c *Client) NodeFromLog(ctx context.Context, buildPath string) (string, bool, error) {
	u := *c.base
	u.Path = strings.TrimRight(u.Path, "/") + buildPath + "/consoleText"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", c.ua)
	if c.user != "" {
		req.SetBasicAuth(c.user, c.tok)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusNotFound:
		return "", false, ErrNotFound
	case resp.StatusCode >= 400:
		return "", false, fmt.Errorf("GET %s: %s", u.Path, resp.Status)
	}
	head, err := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if err != nil && len(head) == 0 {
		return "", false, err
	}
	m := runningOn.FindSubmatch(head)
	if m == nil {
		return "", false, nil
	}
	if name := string(m[1]); name != BuiltInName {
		return name, true, nil
	}
	return "", true, nil
}
