# Metrics reference

All metrics are prefixed `testops_`. Build, stage and test metrics share the **same label schema**:

| Label | Source | Notes |
|---|---|---|
| `jenkins_job` | Full job name, e.g. `shop/e2e/nightly` | Not called `job` because Prometheus overwrites that label when scraping |
| `type` | `rules[].type` (or `default_type`; per-test override with `suites:`) | unit, integration, e2e, ... |
| *custom labels* | Static `labels`, regex named groups, `parameters` mapping | e.g. `project`, `team`, `version`, `environment`, `browser`. Series without a value carry an empty string |

The sections below list the extra labels each metric adds. In the examples `…` stands for the shared labels above.

## Builds

| Metric | Type | Extra labels | Meaning |
|---|---|---|---|
| `testops_builds_total` | counter | `result` | Completed builds. `result` is `success`, `unstable`, `failure`, `aborted`, `not_built`. **UNSTABLE = the build ran but tests failed.** |
| `testops_build_duration_seconds` | histogram | | Duration of completed builds |
| `testops_build_queue_seconds` | histogram | | Time spent waiting for an executor (needs Pipeline Stage View) |
| `testops_builds_running` | gauge | | Builds running right now |
| `testops_last_build_info` | gauge (always 1) | `build`, `result`, `revision` | The latest completed build of each job. Replaced on every new build |
| `testops_last_build_timestamp_seconds` | gauge | | Start time of the latest completed build |
| `testops_last_build_duration_seconds` | gauge | | Duration of the latest completed build |

## Tests: aggregates (cheap, always on)

| Metric | Type | Extra labels | Meaning |
|---|---|---|---|
| `testops_tests_total` | counter | `status` | Test executions: `passed`, `failed`, `skipped`. Split by `type`, so a pipeline running unit and e2e tests (via `suites:`) reports both |
| `testops_last_build_tests` | gauge | `status` | Same counts for the latest completed build only |

## Tests: per test (bounded, see [cardinality](architecture.md#cardinality-budget))

| Metric | Type | Extra labels | Meaning |
|---|---|---|---|
| `testops_test_failures_total` | counter | `class`, `test` | Failures of a test. **Only exists for tests that failed at least once** |
| `testops_test_runs_total` | counter | `class`, `test` | Executions of those tests, counted from their first failure. Denominator for the failure ratio |
| `testops_test_flaky_transitions_total` | counter | `class`, `test` | Pass↔fail flips between consecutive builds of the **same revision** |
| `testops_test_duration_seconds` | gauge | `class`, `test` | Slowest `tests.top_slowest` tests of the latest build of each job |

### Tests: verdicts

For every test that has failed. See [Test verdicts](classification.md) for the rules.

| Metric | Type | Extra labels | Meaning |
|---|---|---|---|
| `testops_test_classification` | gauge | `class`, `test`, `pattern`, `reason` | Verdict of the test. Value is always `1`. `pattern` is `flaky`, `regression`, `fixed`, `environmental` or `ambiguous`; `reason` is a fixed code such as `same_revision_flip` or `active_regression`. One series per test: it is replaced when the verdict changes |
| `testops_test_flakiness_score` | gauge | `class`, `test` | How flaky the test looks, from 0 (not flaky) to 1 (flaky) |

The text explanation and the history behind each verdict are served by `GET /api/v1/tests`, not as labels.

## Pipeline stages

| Metric | Type | Extra labels | Meaning |
|---|---|---|---|
| `testops_stage_duration_seconds` | histogram | `stage` | Stage duration, excluding time waiting for human input. Stages that did not run are ignored |
| `testops_stage_runs_total` | counter | `stage`, `result` | Stage executions: `success`, `failure`, `unstable`, `aborted` |
| `testops_last_stage_duration_seconds` | gauge | `stage` | Stage durations of the latest build, for a breakdown chart |

## Exporter health

| Metric | Type | Meaning |
|---|---|---|
| `testops_exporter_last_poll_success` | gauge | 1 if the last poll had no errors |
| `testops_exporter_last_poll_timestamp_seconds` | gauge | When the last poll finished |
| `testops_exporter_poll_duration_seconds` | gauge | How long it took |
| `testops_exporter_poll_errors_total` | counter (`phase`) | Errors by phase: `discovery`, `builds`, `tests`, `stages`, `state` |
| `testops_exporter_jobs` | gauge | Jobs being monitored |
| `testops_exporter_builds_ingested_total` | counter | Builds processed |
| `testops_exporter_dropped_series_total` | counter | Per-test series refused because `tests.max_series` was reached |
| `testops_exporter_build_info` | gauge (`version`) | Exporter version |

Standard Go runtime and process metrics (`go_*`, `process_*`) are included too.

## Query cookbook

```promql
# Pass rate per test type, last 24 h
sum by (type)(increase(testops_tests_total{status="passed"}[24h]))
  / sum by (type)(increase(testops_tests_total{status=~"passed|failed"}[24h]))

# Share of builds that are fully green, per job
sum by (jenkins_job)(increase(testops_builds_total{result="success"}[7d]))
  / sum by (jenkins_job)(increase(testops_builds_total[7d]))

# Top 10 flaky tests this week
topk(10, sum by (jenkins_job, class, test)(increase(testops_test_flaky_transitions_total[7d])) > 0)

# Failure ratio of each test that failed at least once
sum by (jenkins_job, class, test)(increase(testops_test_failures_total[7d]))
  / sum by (jenkins_job, class, test)(increase(testops_test_runs_total[7d]))

# p95 duration of a stage
histogram_quantile(0.95, sum by (le)(increase(testops_stage_duration_seconds_bucket{stage="E2E tests"}[7d])))

# Pass rate of each version in each environment
sum by (version, environment)(increase(testops_tests_total{status="passed"}[7d]))
  / sum by (version, environment)(increase(testops_tests_total{status=~"passed|failed"}[7d]))

# How many failing tests are in each verdict
count by (pattern)(testops_test_classification)

# The most flaky tests right now, and why
topk(10, testops_test_flakiness_score) * on(jenkins_job, class, test) group_left(reason) testops_test_classification

# Pipelines that stopped running
time() - testops_last_build_timestamp_seconds > 3 * 86400
```

## Coming from the previous exporter?

The first version of this project exposed `jenkins_build_*` gauges with a `buildid` label. They are **not** emitted any more: gauges that describe a single build cannot be summed over time and they create an endless stream of series. The mapping to the new model:

| Old | New |
|---|---|
| `jenkins_build_success` | `testops_builds_total{result="success"}` |
| `jenkins_build_duration_seconds` | `testops_build_duration_seconds` (histogram) |
| `jenkins_build_test_count{result=...}` | `testops_tests_total{status=...}` |
| `jenkins_build_test_case_failure_age` | `testops_test_failures_total` + `testops_test_flaky_transitions_total` |
| `jenkins_build_pipeline_duration_seconds` | `testops_stage_duration_seconds` / `testops_last_stage_duration_seconds` |
| `jenkins_running_build*` | `testops_builds_running` |
