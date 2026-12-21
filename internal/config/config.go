// Package config loads and validates the exporter configuration (YAML).
package config

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/srbarrios/jenkins-testops-exporter/internal/classify"
)

// Config is the root of the YAML configuration file.
type Config struct {
	Listen    string    `yaml:"listen"`
	Jenkins   Jenkins   `yaml:"jenkins"`
	Collector Collector `yaml:"collector"`
	Discovery Discovery `yaml:"discovery"`
	Rules     []Rule    `yaml:"rules"`
	Suites    []Suite   `yaml:"suites"`
	Tests     Tests     `yaml:"tests"`
	Stages    Stages    `yaml:"stages"`
	Capacity  Capacity  `yaml:"capacity"`

	BuildLabels BuildLabels `yaml:"build_labels"`
	Buckets     Buckets     `yaml:"buckets"`

	// DefaultType is used for jobs that match no rule.
	DefaultType string `yaml:"default_type"`
}

// Jenkins holds the connection settings.
type Jenkins struct {
	URL                string        `yaml:"url"`
	User               string        `yaml:"user"`
	Token              string        `yaml:"token"` // API token (or password). Supports ${ENV_VAR}.
	Timeout            time.Duration `yaml:"timeout"`
	InsecureSkipVerify bool          `yaml:"insecure_skip_verify"`
	CAFile             string        `yaml:"ca_file"`
}

// Collector controls how Jenkins is polled.
type Collector struct {
	PollInterval    time.Duration `yaml:"poll_interval"`
	Concurrency     int           `yaml:"concurrency"`
	MaxBuildsPerJob int           `yaml:"max_builds_per_job"` // look-back window per poll
	InitialBackfill int           `yaml:"initial_backfill"`   // builds ingested the first time a job is seen (default 10)
	StateFile       string        `yaml:"state_file"`         // optional; avoids double counting across restarts
	RecentBuilds    *int          `yaml:"recent_builds"`      // builds listed per job in testops_recent_build_* (default 20, 0 = off)
}

// Discovery selects which jobs are monitored. Jobs are discovered recursively
// through folders, organization folders and multibranch projects.
type Discovery struct {
	Include []string `yaml:"include"` // regexes on the full job name (folder/job/branch); empty = everything
	Exclude []string `yaml:"exclude"`
	Jobs    []string `yaml:"jobs"` // explicit full job names, added to the discovered set

	include []*regexp.Regexp
	exclude []*regexp.Regexp
}

// Rule classifies jobs. The first rule whose Match regex matches the full job
// name wins. Named capture groups in Match become metric labels.
type Rule struct {
	Name       string            `yaml:"name"`
	Match      string            `yaml:"match"`
	Type       string            `yaml:"type"`       // unit, integration, e2e, ... (free text)
	Labels     map[string]string `yaml:"labels"`     // static labels, e.g. team: platform
	Parameters map[string]string `yaml:"parameters"` // build parameter -> label (e.g. VERSION: version)

	re *regexp.Regexp
}

// Suite overrides the test type for test classes matching a regex. It lets one
// pipeline that runs several kinds of tests report them separately.
type Suite struct {
	Match string `yaml:"match"` // regex on className
	Type  string `yaml:"type"`

	re *regexp.Regexp
}

// Tests controls per-test metrics (the highest-cardinality part).
type Tests struct {
	Enabled       *bool  `yaml:"enabled"`
	TopSlowest    int    `yaml:"top_slowest"`    // slowest N tests of the last build exported as gauges
	MaxSeries     int    `yaml:"max_series"`     // cap on tracked (failing/flaky) tests
	FlakyMode     string `yaml:"flaky_mode"`     // "revision" (default) or "any"
	RevisionParam string `yaml:"revision_param"` // build parameter used as revision when SCM data is absent

	Classification VerdictConfig `yaml:"classification"`
	FailureCauses  FailureCauses `yaml:"failure_causes"`
}

// FailureCauses groups the error messages of failed tests into a few causes
// (timeout, connection, assertion...). The first rule that matches wins. With
// no rules a built-in list is used. Infra marks causes that point at the
// infrastructure; they feed the verdict of the test.
type FailureCauses struct {
	Enabled *bool       `yaml:"enabled"`
	Rules   []CauseRule `yaml:"rules"`
}

// CauseRule maps an error message pattern to a cause.
type CauseRule struct {
	Cause string `yaml:"cause"`
	Match string `yaml:"match"`
	Infra bool   `yaml:"infra"`

	re *regexp.Regexp
}

// CauseNone is used for a failure that carries no error message.
const CauseNone = "unknown"

// CauseOtherName is used when no rule matches.
const CauseOtherName = "other"

var defaultCauseRules = []CauseRule{
	{Cause: "out_of_memory", Match: `(?i)out ?of ?memory|java heap space|\bOOM\b`, Infra: true},
	{Cause: "timeout", Match: `(?i)timed?[ -]?out|deadline exceeded`, Infra: true},
	{Cause: "connection", Match: `(?i)connection (refused|reset|closed|aborted)|ECONNREFUSED|ECONNRESET|broken pipe|unreachable|no route to host|ConnectException|socket hang up`, Infra: true},
	{Cause: "dns", Match: `(?i)unknown ?host|name or service not known|could not resolve|getaddrinfo|ENOTFOUND`, Infra: true},
	{Cause: "server_error", Match: `(?i)internal server error|bad gateway|service unavailable|gateway time-?out|(http|status)( status)?( code)?:? ?50[0234]\b`, Infra: true},
	{Cause: "disk", Match: `(?i)no space left|disk (is )?full`, Infra: true},
	{Cause: "element_not_found", Match: `(?i)no such element|element (not found|not interactable)|stale ?element|unable to locate`},
	{Cause: "assertion", Match: `(?i)assert|expected|comparison ?failure|to (be|equal)`},
}

// FailureCause returns the cause of a failure message and whether it points at
// the infrastructure.
func (c *Config) FailureCause(msg string) (string, bool) {
	if strings.TrimSpace(msg) == "" {
		return CauseNone, false
	}
	for i := range c.Tests.FailureCauses.Rules {
		r := &c.Tests.FailureCauses.Rules[i]
		if r.re.MatchString(msg) {
			return r.Cause, r.Infra
		}
	}
	return CauseOtherName, false
}

// VerdictConfig tunes the verdict (flaky, regression, fixed, environmental)
// given to every test that has failed. Thresholds are counted in builds.
type VerdictConfig struct {
	Enabled             *bool   `yaml:"enabled"`
	Window              int     `yaml:"window"`                   // builds of history kept per test
	FlakyMinFlips       int     `yaml:"flaky_min_flips"`          // pass/fail flips that make a test flaky when revisions are unknown
	FixedAfter          int     `yaml:"fixed_after"`              // consecutive passes after which old failures count as healed
	RegressionMinStreak int     `yaml:"regression_min_streak"`    // consecutive failures that make a regression
	ClusterMaxStreak    int     `yaml:"cluster_max_streak"`       // longest failure burst still treated as a flaky cluster
	SporadicMaxRate     float64 `yaml:"sporadic_max_rate"`        // failure rate under which isolated failures are "sporadic"
	EnvironmentalMin    int     `yaml:"environmental_min_builds"` // builds needed to call an always-failing test environmental
	InfraMinFailures    int     `yaml:"infra_min_failures"`       // failures needed before error messages can make a test environmental
	InfraShare          float64 `yaml:"infra_share"`              // share of infrastructure errors among the failures that makes it environmental
}

// Params converts the settings into the rule thresholds of package classify.
func (c VerdictConfig) Params() classify.Params {
	return classify.Params{
		FlakyMinFlips:       c.FlakyMinFlips,
		FixedAfter:          c.FixedAfter,
		RegressionMinStreak: c.RegressionMinStreak,
		ClusterMaxStreak:    c.ClusterMaxStreak,
		SporadicMaxRate:     c.SporadicMaxRate,
		EnvironmentalMin:    c.EnvironmentalMin,
		InfraMinFailures:    c.InfraMinFailures,
		InfraShare:          c.InfraShare,
	}
}

func (c *VerdictConfig) applyDefaults() error {
	d := classify.DefaultParams()
	if c.Enabled == nil {
		t := true
		c.Enabled = &t
	}
	if c.Window == 0 {
		c.Window = 50
	}
	if c.FlakyMinFlips == 0 {
		c.FlakyMinFlips = d.FlakyMinFlips
	}
	if c.FixedAfter == 0 {
		c.FixedAfter = d.FixedAfter
	}
	if c.RegressionMinStreak == 0 {
		c.RegressionMinStreak = d.RegressionMinStreak
	}
	if c.ClusterMaxStreak == 0 {
		c.ClusterMaxStreak = d.ClusterMaxStreak
	}
	if c.SporadicMaxRate == 0 {
		c.SporadicMaxRate = d.SporadicMaxRate
	}
	if c.EnvironmentalMin == 0 {
		c.EnvironmentalMin = d.EnvironmentalMin
	}
	if c.InfraMinFailures == 0 {
		c.InfraMinFailures = d.InfraMinFailures
	}
	if c.InfraShare == 0 {
		c.InfraShare = d.InfraShare
	}
	switch {
	case c.Window < 5 || c.Window > 500:
		return fmt.Errorf("tests.classification.window must be between 5 and 500 builds")
	case c.FlakyMinFlips < 1 || c.FixedAfter < 1 || c.RegressionMinStreak < 1 || c.ClusterMaxStreak < 1 || c.EnvironmentalMin < 1:
		return fmt.Errorf("tests.classification thresholds must be positive")
	case c.SporadicMaxRate <= 0 || c.SporadicMaxRate > 1:
		return fmt.Errorf("tests.classification.sporadic_max_rate must be in (0, 1]")
	case c.FixedAfter > c.Window:
		return fmt.Errorf("tests.classification.fixed_after (%d) cannot exceed window (%d)", c.FixedAfter, c.Window)
	case c.InfraMinFailures < 1 || c.InfraShare <= 0 || c.InfraShare > 1:
		return fmt.Errorf("tests.classification.infra_min_failures must be positive and infra_share in (0, 1]")
	case c.EnvironmentalMin > c.Window:
		return fmt.Errorf("tests.classification.environmental_min_builds (%d) cannot exceed window (%d)", c.EnvironmentalMin, c.Window)
	}
	return nil
}

// BuildLabels turns facts that Jenkins knows about every build into labels on
// all the job metrics. Each one is off until you name its label, because every
// label multiplies the number of series.
type BuildLabels struct {
	// Agent is the label that holds the agent (node) that ran the build.
	// Values must stay bounded: use AgentAliases for ephemeral agents.
	Agent        string  `yaml:"agent"`
	AgentAliases []Alias `yaml:"agent_aliases"`

	// Cause is the label that holds why the build started: timer, scm, user,
	// upstream, replay, remote or other (always bounded).
	Cause string `yaml:"cause"`
}

// Alias rewrites a value that matches Match to As. As may use $1, $2...
type Alias struct {
	Match string `yaml:"match"`
	As    string `yaml:"as"`

	re *regexp.Regexp
}

// Synthetic build parameters: the collector stores facts about a build under
// these names so that the usual parameter-to-label mapping applies to them.
const (
	ParamAgent = "@agent"
	ParamCause = "@cause"
)

// BuildFacts are the facts about a build that can become labels.
type BuildFacts struct {
	Node      string
	NodeKnown bool
	Cause     string
}

// builtInNode is how the node that runs builds on the controller itself is shown.
const builtInNode = "built-in"

// AgentName is the label value for the agent that ran a build.
func (c *Config) AgentName(raw string, known bool) string {
	if !known {
		return "unknown"
	}
	if raw == "" {
		return builtInNode
	}
	for i := range c.BuildLabels.AgentAliases {
		a := &c.BuildLabels.AgentAliases[i]
		if a.re.MatchString(raw) {
			return a.re.ReplaceAllString(raw, a.As)
		}
	}
	return raw
}

// WithBuildLabels returns the build parameters plus the synthetic ones that
// are switched on, ready to be used by Classification.Params.
func (c *Config) WithBuildLabels(params map[string]string, f BuildFacts) map[string]string {
	if c.BuildLabels.Agent == "" && c.BuildLabels.Cause == "" {
		return params
	}
	out := make(map[string]string, len(params)+2)
	for k, v := range params {
		out[k] = v
	}
	if c.BuildLabels.Agent != "" {
		out[ParamAgent] = c.AgentName(f.Node, f.NodeKnown)
	}
	if c.BuildLabels.Cause != "" {
		out[ParamCause] = f.Cause
	}
	return out
}

// syntheticParams maps the synthetic parameters that are on to their label.
func (c *Config) syntheticParams() map[string]string {
	out := map[string]string{}
	if c.BuildLabels.Agent != "" {
		out[ParamAgent] = c.BuildLabels.Agent
	}
	if c.BuildLabels.Cause != "" {
		out[ParamCause] = c.BuildLabels.Cause
	}
	return out
}

// Capacity controls the Jenkins-wide queue and executor metrics. They describe
// the controller, not a job, so they carry no job labels.
type Capacity struct {
	Enabled *bool `yaml:"enabled"`
}

// Stages controls pipeline stage metrics.
type Stages struct {
	Enabled *bool    `yaml:"enabled"`
	Exclude []string `yaml:"exclude"` // regexes of stage names to ignore

	exclude []*regexp.Regexp
}

// Buckets configures histogram buckets (seconds).
type Buckets struct {
	Build []float64 `yaml:"build"`
	Stage []float64 `yaml:"stage"`
	Queue []float64 `yaml:"queue"`
}

var envRe = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)

// Load reads, expands ${ENV} references, applies defaults and validates.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(raw)
}

// Parse parses YAML bytes into a validated Config.
func Parse(raw []byte) (*Config, error) {
	// Only the ${VAR} form is expanded, so regexes ending in "$" stay intact.
	expanded := envRe.ReplaceAllStringFunc(string(raw), func(s string) string {
		return os.Getenv(envRe.FindStringSubmatch(s)[1])
	})
	var c Config
	dec := yaml.NewDecoder(strings.NewReader(expanded))
	dec.KnownFields(true)
	if err := dec.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.finish(); err != nil {
		return nil, err
	}
	return &c, nil
}

func (c *Config) finish() error {
	if c.Listen == "" {
		c.Listen = ":9118"
	}
	if c.Jenkins.URL == "" {
		return fmt.Errorf("jenkins.url is required")
	}
	if c.Jenkins.Timeout <= 0 {
		c.Jenkins.Timeout = 30 * time.Second
	}
	if c.Collector.PollInterval <= 0 {
		c.Collector.PollInterval = time.Minute
	}
	if c.Collector.Concurrency <= 0 {
		c.Collector.Concurrency = 4
	}
	if c.Collector.MaxBuildsPerJob <= 0 {
		c.Collector.MaxBuildsPerJob = 25
	}
	if c.Collector.InitialBackfill <= 0 {
		c.Collector.InitialBackfill = 10
	}
	if c.Collector.RecentBuilds == nil {
		n := 20
		c.Collector.RecentBuilds = &n
	}
	if n := *c.Collector.RecentBuilds; n < 0 || n > 100 {
		return fmt.Errorf("collector.recent_builds must be between 0 and 100, got %d", n)
	}
	if c.DefaultType == "" {
		c.DefaultType = "other"
	}
	if c.Tests.Enabled == nil {
		t := true
		c.Tests.Enabled = &t
	}
	if c.Tests.FailureCauses.Enabled == nil {
		t := true
		c.Tests.FailureCauses.Enabled = &t
	}
	if len(c.Tests.FailureCauses.Rules) == 0 {
		c.Tests.FailureCauses.Rules = append([]CauseRule(nil), defaultCauseRules...)
	}
	if c.Tests.TopSlowest == 0 {
		c.Tests.TopSlowest = 20
	}
	if c.Tests.MaxSeries <= 0 {
		c.Tests.MaxSeries = 5000
	}
	switch c.Tests.FlakyMode {
	case "":
		c.Tests.FlakyMode = "revision"
	case "revision", "any":
	default:
		return fmt.Errorf("tests.flaky_mode must be \"revision\" or \"any\"")
	}
	if err := c.Tests.Classification.applyDefaults(); err != nil {
		return err
	}
	if c.Capacity.Enabled == nil {
		t := true
		c.Capacity.Enabled = &t
	}
	if c.Stages.Enabled == nil {
		t := true
		c.Stages.Enabled = &t
	}
	if len(c.Buckets.Build) == 0 {
		c.Buckets.Build = []float64{30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400}
	}
	if len(c.Buckets.Stage) == 0 {
		c.Buckets.Stage = []float64{5, 15, 30, 60, 120, 300, 600, 1200, 1800, 3600}
	}
	if len(c.Buckets.Queue) == 0 {
		c.Buckets.Queue = []float64{1, 5, 15, 30, 60, 300, 900, 1800, 3600}
	}

	var err error
	if c.Discovery.include, err = compileAll(c.Discovery.Include); err != nil {
		return fmt.Errorf("discovery.include: %w", err)
	}
	if c.Discovery.exclude, err = compileAll(c.Discovery.Exclude); err != nil {
		return fmt.Errorf("discovery.exclude: %w", err)
	}
	if c.Stages.exclude, err = compileAll(c.Stages.Exclude); err != nil {
		return fmt.Errorf("stages.exclude: %w", err)
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		if r.Type == "" {
			return fmt.Errorf("rules[%d]: type is required", i)
		}
		if r.Match == "" {
			return fmt.Errorf("rules[%d]: match is required", i)
		}
		if r.re, err = regexp.Compile(r.Match); err != nil {
			return fmt.Errorf("rules[%d].match: %w", i, err)
		}
	}
	for i := range c.Suites {
		s := &c.Suites[i]
		if s.Type == "" || s.Match == "" {
			return fmt.Errorf("suites[%d]: match and type are required", i)
		}
		if s.re, err = regexp.Compile(s.Match); err != nil {
			return fmt.Errorf("suites[%d].match: %w", i, err)
		}
	}
	for i := range c.Tests.FailureCauses.Rules {
		r := &c.Tests.FailureCauses.Rules[i]
		if r.Cause == "" || r.Match == "" || !labelRe.MatchString(r.Cause) {
			return fmt.Errorf("tests.failure_causes.rules[%d]: cause (letters, digits, _) and match are required", i)
		}
		if r.Cause == CauseNone || r.Cause == CauseOtherName {
			return fmt.Errorf("tests.failure_causes.rules[%d]: %q is reserved", i, r.Cause)
		}
		if r.re, err = regexp.Compile(r.Match); err != nil {
			return fmt.Errorf("tests.failure_causes.rules[%d].match: %w", i, err)
		}
	}
	for i := range c.BuildLabels.AgentAliases {
		a := &c.BuildLabels.AgentAliases[i]
		if a.Match == "" {
			return fmt.Errorf("build_labels.agent_aliases[%d]: match is required", i)
		}
		if a.re, err = regexp.Compile(a.Match); err != nil {
			return fmt.Errorf("build_labels.agent_aliases[%d].match: %w", i, err)
		}
	}
	if err := c.checkSyntheticClash(); err != nil {
		return err
	}
	return c.validateLabels()
}

// checkSyntheticClash rejects a build label that a rule already defines.
func (c *Config) checkSyntheticClash() error {
	for _, l := range c.syntheticParams() {
		for i := range c.Rules {
			r := &c.Rules[i]
			if _, ok := r.Labels[l]; ok {
				return fmt.Errorf("label %q is used by build_labels and by rules[%d].labels", l, i)
			}
			for _, gn := range r.re.SubexpNames() {
				if gn == l {
					return fmt.Errorf("label %q is used by build_labels and by a capture group of rules[%d]", l, i)
				}
			}
			for _, pl := range r.Parameters {
				if pl == l {
					return fmt.Errorf("label %q is used by build_labels and by rules[%d].parameters", l, i)
				}
			}
		}
	}
	return nil
}

func compileAll(in []string) ([]*regexp.Regexp, error) {
	out := make([]*regexp.Regexp, 0, len(in))
	for _, s := range in {
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, err
		}
		out = append(out, re)
	}
	return out, nil
}

// Selected reports whether a job full name passes include/exclude filters.
func (d *Discovery) Selected(name string) bool {
	for _, re := range d.exclude {
		if re.MatchString(name) {
			return false
		}
	}
	if len(d.include) == 0 {
		return true
	}
	for _, re := range d.include {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// StageExcluded reports whether a stage name must be ignored.
func (s *Stages) StageExcluded(name string) bool {
	for _, re := range s.exclude {
		if re.MatchString(name) {
			return true
		}
	}
	return false
}

// Classification is the result of matching a job against the rules.
type Classification struct {
	Type   string
	Labels map[string]string // static + named-group labels
	Params map[string]string // build parameter name -> label name
}

// Classify returns the type and labels for a job.
func (c *Config) Classify(job string) Classification {
	for i := range c.Rules {
		r := &c.Rules[i]
		m := r.re.FindStringSubmatch(job)
		if m == nil {
			continue
		}
		labels := map[string]string{}
		for k, v := range r.Labels {
			labels[k] = v
		}
		for gi, gn := range r.re.SubexpNames() {
			if gn != "" && gi < len(m) {
				labels[gn] = m[gi]
			}
		}
		return Classification{Type: r.Type, Labels: labels, Params: c.withSynthetic(r.Parameters)}
	}
	return Classification{Type: c.DefaultType, Labels: map[string]string{}, Params: c.withSynthetic(nil)}
}

func (c *Config) withSynthetic(p map[string]string) map[string]string {
	syn := c.syntheticParams()
	if len(syn) == 0 {
		return p
	}
	out := make(map[string]string, len(p)+len(syn))
	for k, v := range p {
		out[k] = v
	}
	for k, v := range syn {
		out[k] = v
	}
	return out
}

// SuiteType returns the type override for a test class, or fallback.
func (c *Config) SuiteType(className, fallback string) string {
	for i := range c.Suites {
		if c.Suites[i].re.MatchString(className) {
			return c.Suites[i].Type
		}
	}
	return fallback
}

// HasSuiteRules reports whether any per-suite type override exists.
func (c *Config) HasSuiteRules() bool { return len(c.Suites) > 0 }

// LabelNames returns the sorted union of every custom label produced by the
// rules (static labels, regex groups and parameter labels). They form the
// shared label schema of all metrics, after the fixed "jenkins_job" and "type".
func (c *Config) LabelNames() []string {
	set := map[string]struct{}{}
	for _, l := range c.syntheticParams() {
		set[l] = struct{}{}
	}
	for i := range c.Rules {
		r := &c.Rules[i]
		for k := range r.Labels {
			set[k] = struct{}{}
		}
		for _, gn := range r.re.SubexpNames() {
			if gn != "" {
				set[gn] = struct{}{}
			}
		}
		for _, l := range r.Parameters {
			set[l] = struct{}{}
		}
	}
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var labelRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// validateLabels rejects custom label names that would clash with the fixed ones.
func (c *Config) validateLabels() error {
	// "job" and "instance" are added by Prometheus itself when scraping.
	reserved := map[string]bool{"jenkins_job": true, "job": true, "instance": true, "type": true, "result": true, "status": true,
		"stage": true, "class": true, "test": true, "build": true, "revision": true, "le": true, "quantile": true}
	for _, l := range c.LabelNames() {
		if !labelRe.MatchString(l) || reserved[l] || strings.HasPrefix(l, "__") {
			return fmt.Errorf("invalid or reserved label name %q", l)
		}
	}
	return nil
}
