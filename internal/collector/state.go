package collector

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"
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
}

type persistedJob struct {
	LastBuild int      `json:"last_build"`
	Revision  string   `json:"revision,omitempty"`
	Failed    []string `json:"failed,omitempty"`
	HasReport bool     `json:"has_report,omitempty"`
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
		js := &jobState{LastBuild: pj.LastBuild, Revision: pj.Revision, hasReport: pj.HasReport, failed: map[string]struct{}{}}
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
		js = &jobState{failed: map[string]struct{}{}}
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
		pj := persistedJob{LastBuild: js.LastBuild, Revision: js.Revision, HasReport: js.hasReport}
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
