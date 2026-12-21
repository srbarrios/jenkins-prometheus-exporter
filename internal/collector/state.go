package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
)

const keySep = "\x1f"

func testKey(class, name string) string { return class + keySep + name }

// jobState is what the exporter remembers about a job between polls.
// Each job is only touched by one goroutine at a time.
type jobState struct {
	LastBuild  int    // last build ingested into the counters
	Revision   string // code revision of the last build that had a test report
	failed     map[string]struct{}
	hasReport  bool // a previous test report exists (needed to detect flips)
	gaugeBuild int  // build number the "last build" gauges currently describe

	// Classification input. mu guards hist, which the HTTP API reads while a
	// poll may be writing it; reports is only touched by the job's goroutine.
	mu      sync.RWMutex
	hist    map[string]*testHist
	reports int // builds with a test report that were counted

	recent []recentBuild // newest last, at most collector.recent_builds

	red *redRun // streak of unsuccessful builds, nil while the job is green
}

type persistedJob struct {
	LastBuild int      `json:"last_build"`
	Revision  string   `json:"revision,omitempty"`
	Failed    []string `json:"failed,omitempty"`
	HasReport bool     `json:"has_report,omitempty"`

	Reports int                      `json:"reports,omitempty"`
	Revs    []string                 `json:"revs,omitempty"` // revision table referenced by Hist
	Hist    map[string]persistedHist `json:"hist,omitempty"`

	Recent []recentBuild `json:"recent,omitempty"`
	Red    *redRun       `json:"red,omitempty"`
}

// persistedHist stores a history compactly: "PPFP" for the outcomes and, per
// outcome, an index into the job's revision table (-1 when unknown).
type persistedHist struct {
	Type   string            `json:"type,omitempty"`
	Labels map[string]string `json:"labels,omitempty"`
	Out    string            `json:"out"`
	Rev    []int             `json:"rev,omitempty"`
	Seen   int               `json:"seen,omitempty"`
	Cause  string            `json:"cause,omitempty"`
}

type persisted struct {
	Jobs    map[string]persistedJob `json:"jobs"`
	Tracked []string                `json:"tracked,omitempty"`
}

// State keeps per-job progress and the set of tracked (failing) tests.
// Persisting it (collector.state_file) prevents counters from double
// counting builds after a restart.
type State struct {
	mu      sync.Mutex
	jobs    map[string]*jobState
	tracked map[string]struct{}
	path    string
}

func newState(path string) (*State, error) {
	s := &State{jobs: map[string]*jobState{}, tracked: map[string]struct{}{}, path: path}
	if path == "" {
		return s, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read state: %w", err)
	}
	var p persisted
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("parse state %s: %w", path, err)
	}
	for name, pj := range p.Jobs {
		js := &jobState{LastBuild: pj.LastBuild, Revision: pj.Revision, hasReport: pj.HasReport, failed: map[string]struct{}{},
			hist: map[string]*testHist{}, reports: pj.Reports, recent: pj.Recent, red: pj.Red}
		for key, ph := range pj.Hist {
			th := &testHist{Type: ph.Type, Labels: ph.Labels, Seen: ph.Seen, LastCause: ph.Cause, Out: make([]classify.Outcome, len(ph.Out))}
			for i, c := range ph.Out {
				th.Out[i].Fail = c == 'F' || c == 'I'
				th.Out[i].Infra = c == 'I'
				if i < len(ph.Rev) && ph.Rev[i] >= 0 && ph.Rev[i] < len(pj.Revs) {
					th.Out[i].Rev = pj.Revs[ph.Rev[i]]
				}
			}
			js.hist[key] = th
		}
		for _, k := range pj.Failed {
			js.failed[k] = struct{}{}
		}
		s.jobs[name] = js
	}
	for _, k := range p.Tracked {
		s.tracked[k] = struct{}{}
	}
	return s, nil
}

func (s *State) job(name string) *jobState {
	s.mu.Lock()
	defer s.mu.Unlock()
	js, ok := s.jobs[name]
	if !ok {
		js = &jobState{failed: map[string]struct{}{}, hist: map[string]*testHist{}}
		s.jobs[name] = js
	}
	return js
}

func (s *State) isTracked(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.tracked[key]
	return ok
}

// track adds key to the tracked set unless the cap is reached.
func (s *State) track(key string, max int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.tracked[key]; ok {
		return true
	}
	if len(s.tracked) >= max {
		return false
	}
	s.tracked[key] = struct{}{}
	return true
}

// save writes the state atomically. A no-op without a state file.
func (s *State) save() error {
	if s.path == "" {
		return nil
	}
	s.mu.Lock()
	p := persisted{Jobs: map[string]persistedJob{}}
	for name, js := range s.jobs {
		pj := persistedJob{LastBuild: js.LastBuild, Revision: js.Revision, HasReport: js.hasReport, Reports: js.reports, Recent: js.recent, Red: js.red}
		js.mu.RLock()
		if len(js.hist) > 0 {
			pj.Hist = make(map[string]persistedHist, len(js.hist))
			revIdx := map[string]int{}
			for key, th := range js.hist {
				ph := persistedHist{Type: th.Type, Labels: th.Labels, Seen: th.Seen, Cause: th.LastCause, Out: persistString(th.Out)}
				known := false
				idx := make([]int, len(th.Out))
				for i, o := range th.Out {
					idx[i] = -1
					if o.Rev == "" {
						continue
					}
					known = true
					n, ok := revIdx[o.Rev]
					if !ok {
						n = len(pj.Revs)
						revIdx[o.Rev] = n
						pj.Revs = append(pj.Revs, o.Rev)
					}
					idx[i] = n
				}
				if known {
					ph.Rev = idx
				}
				pj.Hist[key] = ph
			}
		}
		js.mu.RUnlock()
		for k := range js.failed {
			pj.Failed = append(pj.Failed, k)
		}
		sort.Strings(pj.Failed)
		p.Jobs[name] = pj
	}
	for k := range s.tracked {
		p.Tracked = append(p.Tracked, k)
	}
	s.mu.Unlock()
	sort.Strings(p.Tracked)

	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.path)
}
