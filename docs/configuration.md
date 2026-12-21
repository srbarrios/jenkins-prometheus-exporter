# Configuration

The exporter reads one YAML file (`-config path`). Only `jenkins.url` is required. Unknown keys are rejected, so typos fail at start-up instead of being silently ignored. `${NAME}` is replaced by the environment variable `NAME` (only that form, so regexes ending in `$` are safe).

Check a file without running anything:

```bash
jenkins-testops-exporter -config config.yaml -check-config
# configuration OK: 3 rule(s), custom labels [browser environment project suite team version]
```

A complete, commented example lives in [`examples/config.yaml`](../examples/config.yaml).

## The three-minute setup

```yaml
jenkins:
  url: https://jenkins.example.com
  user: qe-bot
  token: ${JENKINS_TOKEN}

rules:
  - match: '(?i)e2e'
    type: e2e
    parameters: {VERSION: version, ENVIRONMENT: environment}
  - match: '(?i)integration'
    type: integration
  - match: '(?i)unit'
    type: unit
```

Every job that matches no rule is reported with `type="other"`. **Each distinct `type` gets its own Grafana dashboard** ([Dashboards](dashboards.md#adding-your-own-test-types)): generate the ones you use with `python3 hack/gen_dashboards.py --types unit,integration,e2e`.

## `jenkins`

| Key | Default | Description |
|---|---|---|
| `url` | required | Base URL of the controller |
| `user`, `token` | none | Basic auth with a user and an [API token](https://www.jenkins.io/doc/book/system-administration/authenticating-scripted-clients/). The user only needs read permissions |
| `timeout` | `30s` | Per request |
| `ca_file` | none | PEM bundle for a private CA |
| `insecure_skip_verify` | `false` | Disables TLS verification. Logged as a warning. Prefer `ca_file` |

## `collector`

| Key | Default | Description |
|---|---|---|
| `poll_interval` | `60s` | Time between polls |
| `concurrency` | `4` | Jobs processed in parallel |
| `max_builds_per_job` | `25` | How many recent builds are looked at per poll. Must be larger than the number of builds a job can finish between two polls |
| `initial_backfill` | `10` | Builds ingested the first time a job is seen |
| `recent_builds` | `20` | Builds listed per job in `testops_recent_build_*` (0 to 100; `0` turns it off). Each build adds about 6 series, so 20 builds of 50 jobs is about 6,000 series |
| `state_file` | none | JSON file remembering counted builds. **Set it in production**; without it a restart counts up to `initial_backfill` builds again |

## `discovery`

| Key | Description |
|---|---|
| `include` | Regexes on the full job name. Empty = every job |
| `exclude` | Regexes; win over `include` |
| `jobs` | Explicit full names. If `include` is empty, **only** these jobs are polled and the Jenkins tree is not walked (fast, good for very large Jenkins) |

Folders, organization folders and multibranch projects are walked automatically; a branch job is named `repo/branch`.

## `rules`: what kind of tests is this job?

Ordered list, **first match wins**.

| Key | Description |
|---|---|
| `match` | Regex on the full job name. Named groups `(?P<name>...)` become labels |
| `type` | Value of the `type` label |
| `labels` | Static extra labels, e.g. `{team: payments}` |
| `parameters` | Build parameter → label, e.g. `{VERSION: version, TARGET_ENV: environment}` |
| `name` | Free text for humans |

Label names must match `[a-zA-Z_][a-zA-Z0-9_]*` and cannot be `jenkins_job`, `job`, `instance`, `type`, `result`, `status`, `stage`, `class`, `test`, `build`, `revision`, `le` or `quantile`. The set of labels is the union over all rules, so choose them deliberately: **each distinct value multiplies the number of series** (a `version` label is fine; a commit hash is not).

### Recipes

```yaml
# Pipelines named by convention: team-name/<type>-tests/<branch>
- match: '^(?P<team>[^/]+)/(?P<type_hint>unit|integration|e2e)-tests/'
  type: mixed          # `type` is static; use suites: below to split it
```

```yaml
# One Jenkinsfile runs several test types; split them by JUnit class name
suites:
  - match: '\.integration\.'
    type: integration
  - match: '^e2e\.'
    type: e2e
```

`suites` overrides the type for the **test-level** metrics (`testops_tests_total`, per-test series, slowest tests). Build and stage metrics keep the job's type.

## `tests`

| Key | Default | Description |
|---|---|---|
| `enabled` | `true` | Read JUnit reports. Turn off to export only builds and stages |
| `top_slowest` | `20` | Slowest tests per job exported as gauges. `-1` disables |
| `max_series` | `5000` | Maximum number of tests tracked individually. Beyond it, aggregates still count but per-test series are dropped (see `testops_exporter_dropped_series_total`) |
| `flaky_mode` | `revision` | `revision`: only flips on the **same code revision** count. `any`: every pass↔fail flip |
| `revision_param` | none | Build parameter used as revision when the build has no Git data, e.g. `GIT_COMMIT` |
| `classification` | on | Verdict (flaky, regression, fixed, environmental, ambiguous) for every test that has failed. See below |

### `tests.classification`

Every test that has failed gets a [verdict](classification.md) after each build, from its recent history. Thresholds are in builds.

| Key | Default | Description |
|---|---|---|
| `enabled` | `true` | Publish verdicts (metrics and `/api/v1/tests`) |
| `window` | `50` | Builds of history kept per test (5 to 500) |
| `fixed_after` | `20` | Passes in a row after which old failures count as healed |
| `regression_min_streak` | `3` | Failures in a row that make a regression |
| `flaky_min_flips` | `3` | Pass/fail flips that make a test flaky when revisions are unknown |
| `cluster_max_streak` | `6` | Longest burst of failures still treated as a flaky cluster |
| `sporadic_max_rate` | `0.3` | Failure rate under which isolated failures are "sporadic" |
| `environmental_min_builds` | `10` | Builds a test must have failed in every one to be "environmental" |
| `infra_min_failures` | `3` | Failures needed before their error messages can make a test "environmental" |
| `infra_share` | `0.8` | Share of failures with an infrastructure error (see `failure_causes`) that makes it "environmental" |

`fixed_after` and `environmental_min_builds` cannot exceed `window`. Set `collector.state_file` so histories survive restarts.

## `tests.failure_causes`

Groups the error message of every failed test into a few **causes**, so you can see *why* tests fail (timeouts and refused connections point at the environment, assertions at the product or the test) and so that a test that mostly fails with infrastructure errors is called `environmental` instead of flaky.

| Key | Default | Description |
|---|---|---|
| `enabled` | `true` | Read `errorDetails` of failed cases and count them in `testops_test_failure_causes_total{cause}` |
| `rules` | built-in list | Ordered list of `{cause, match, infra}`; the first regex that matches the message wins. `infra: true` marks causes that point at the infrastructure. Replaces the built-in list when given |

Built-in causes: `out_of_memory`, `timeout`, `connection`, `dns`, `server_error`, `disk` (infrastructure) and `element_not_found`, `assertion`. A failure that matches none is `other`; one without a message is `unknown`.

```yaml
tests:
  failure_causes:
    rules:
      - {cause: payment_gateway, match: 'PSP-\d+|payments?.*(timeout|503)', infra: true}
      - {cause: timeout,         match: '(?i)timed? ?out',                  infra: true}
      - {cause: assertion,       match: '(?i)assert|expected'}
```

The series are per cause, never per test, so the cardinality stays small. The latest cause of each test is also in `/api/v1/tests` (`last_failure_cause`).

## `build_labels`

Facts that Jenkins knows about every build, exposed as labels on all the job metrics. Each one is **off until you name its label**, because every label multiplies the number of series.

| Key | Default | Description |
|---|---|---|
| `agent` | *(off)* | Name of the label that holds the agent (node) that ran the build, e.g. `agent`. The built-in node is shown as `built-in`; `unknown` when it cannot be read. Freestyle builds report it directly; for **Pipeline** builds the exporter reads the first `Running on <agent> in ...` line of the console log (one small extra request per build, only the start of the log is read) |
| `agent_aliases` | `[]` | `match` (regex) / `as` pairs that rewrite agent names, to keep the values bounded when agents are ephemeral. `as` may use `$1`... |

```yaml
build_labels:
  agent: agent
  agent_aliases:
    - {match: '^k8s-agent-[a-z0-9]+$', as: k8s-pod}   # one value for every pod
  cause: trigger
```

`cause` separates scheduled runs from manual ones: a nightly run that is red while the manual runs are green points at drift, not at the last commit. When a build lists several causes the most specific wins (a person beats a commit, an upstream build beats a timer).

| `cause` | *(off)* | Name of the label that holds **why the build started**, e.g. `trigger`. Always one of `timer`, `scm` (commit, push, branch event), `user` (started by a person), `upstream`, `replay`, `remote` or `other`, so it is bounded |

Why it matters: a test that fails only on one machine is an **environmental** problem, not a flaky test. With the label you see it in *Pass rate by agent*. The label also reaches the per-test series, so keep the number of values small (they count against `tests.max_series`). The name must not collide with a label from `rules`.

## `capacity`

| Key | Default | Description |
|---|---|---|
| `enabled` | `true` | Read the queue and the agents (`/queue` and `/computer`) for the [capacity metrics](metrics.md#jenkins-capacity-controller-wide-no-job-labels). If the user cannot read them the exporter counts a `capacity` error and carries on |

## `stages`

| Key | Default | Description |
|---|---|---|
| `enabled` | `true` | Read pipeline stages (needs Pipeline Stage View) |
| `exclude` | none | Regexes of stage names to ignore, e.g. `^Declarative: ` |

## `buckets`

Histogram bucket upper bounds in **seconds** for `build`, `stage` and `queue`. Percentiles are estimated from buckets, so put boundaries where your durations live (and around any SLO such as "feedback in under 10 minutes = 600").

## Command line

| Flag | Description |
|---|---|
| `-config` | Path to the YAML (default `config.yaml`) |
| `-check-config` | Validate, print the label schema and exit |
| `-log.level` | `debug`, `info`, `warn`, `error` |
| `-version` | Print the version |

Endpoints: `/metrics` (Prometheus and OpenMetrics), `/-/healthy`, `/-/ready` (ready after the first poll).
