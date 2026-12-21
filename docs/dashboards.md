# Dashboards

**One complete dashboard per type of test.** Unit, integration and e2e suites run on different schedules, fail for different reasons and are reviewed by different people, so they are never mixed. Each type gets its own dashboard that only ever shows that type; a small **Home** dashboard just links to them.

| Dashboard | uid | For |
|---|---|---|
| **TestOps / Home** | `testops-home` | The state of every test type in four numbers, a coloured tile for the latest build of every job, Jenkins reachability and capacity |
| **TestOps / Unit tests** | `testops-unit` | Fast feedback: strict thresholds, slowest tests, feedback time |
| **TestOps / Integration tests** | `testops-integration` | Stage timings first: environment start-up and teardown dominate |
| **TestOps / End-to-end tests** | `testops-e2e` | Flaky tests first, then version × environment (and browser) |
| **TestOps / Contract tests** | `testops-contract` | The demo's fourth type, an example of a custom one |

> The screenshots were generated automatically (`hack/capture_media.py`) from a four-hour run against a real Jenkins with generated test results (`hack/real-jenkins/soak.py`).

![Home](img/home.png)

## What each type dashboard contains

Every type dashboard has the same four sections; the *order* and the *thresholds* depend on the type (see [Profiles](#profiles-make-each-type-feel-different)). The **hidden** `type` variable is fixed per dashboard, so every panel only sees that test type. The visible variables are **Job**, **Version**, **Environment** and **Stage**, which narrow it further.

### Health of the period: *is this suite healthy?*

![Unit tests: summary](img/unit-summary.png)

| Panel | Answers |
|---|---|
| Test pass rate / Green builds | How reliable is the suite? (*Green* counts only `SUCCESS`; `UNSTABLE` means failing tests) |
| Build duration p50 / p95 | Typical and slow feedback time, coloured against the target of the type (10 min for unit, 30 min for integration, 60 min for e2e) |
| Pass rate by job, builds by result, tests by status | Trends and mix over time |
| Result mix of the period / Result of the last build, over time | A donut with the share of OK, unstable and broken builds, and one coloured lane per job showing how its builds turned out over time |
| Last completed builds | State of every job now: build number, result, version, environment, revision |
| Recent builds | The latest builds of each job, newest first: result, failed and passed tests, duration and age. Spot a red streak or a build that never reached the tests |
| Hours since the last build | Which pipelines silently stopped running? |

### Recovery: *how fast do we get green again?*

Median and p90 time to green, red builds before green, the share of recoveries that needed no code change (a high value means the red was the environment or flaky tests), and the jobs that are red right now.

### Flaky, failing and slow tests: *what should we fix next?*

The section opens with *Why do tests fail?*: failed executions grouped by the cause found in their error message (timeout, connection, assertion...).

![E2E tests: flaky, failing and slow](img/e2e-tests.png)

| Panel | Answers | Metric |
|---|---|---|
| **Tests by verdict** and **What is wrong with each test?** | Is a failing test flaky, a real regression, already fixed or dead? With a score, the reason and for how many builds in a row it has been failing | `testops_test_classification` and `testops_test_flakiness_score` ([rules](classification.md)) |
| **Top 20 flaky tests** | Which tests give different results for the same code? | `testops_test_flaky_transitions_total` |
| **Top 20 failed tests** | Which tests fail most often? | `testops_test_failures_total` |
| **Top 20 by failure ratio** | Which tests fail *most of the time* (real bugs, dead tests) vs. occasionally? | failures ÷ runs |
| **Top 20 slowest tests** | Where does the suite spend its time? (with version, environment, browser) | `testops_test_duration_seconds` |
| Flaky flips / failures over time | When did a test start misbehaving? | |

How to read them together: high in *flaky* with a low-to-medium failure ratio is the classic flaky test; a high ratio that is *not* flaky is a consistently broken test or a real regression.

### Jenkins capacity (Home dashboard only)

Capacity is a property of the whole Jenkins, not of a type of test, so it lives in the **Home** dashboard: builds waiting for an executor, the longest wait, busy executors, offline agents, and the queue and executors over time. It answers "is the feedback slow because of the tests or because there is nowhere to run them?".

### Agents and triggers (optional)

The *Versions and environments* section also shows the pass rate and the failed tests **by agent** when `build_labels.agent` is enabled (a suite that is red on one machine only is a machine problem), and the pass rate and the number of builds **by trigger** when `build_labels.cause` is enabled (scheduled, commit, manual, upstream).

### Pipeline stages: *where does the time go?*

![Integration tests: pipeline stages](img/integration-stages.png)

| Panel | Answers |
|---|---|
| Average stage duration (stacked) | The shape of a typical pipeline; the total height is the run time |
| Stage duration p95 | Which stage has bad outliers (flaky infrastructure, retries) |
| Stage breakdown of the last build | Pick one job and see its last run split by stage |
| Slowest stages / Stage failure rate | Candidates for splitting, caching or parallelising |
| Build duration distribution (heatmap) | Is there a second, slower population of builds? |

The **Stage** variable hides noise such as `Checkout` (see also `stages.exclude` in the config).

### Versions and environments: *where does it fail?*

![E2E tests: versions and environments](img/e2e-versions.png)

| Panel | Answers |
|---|---|
| Pass rate by version / environment (/ browser for e2e) | Is a release candidate worse than the previous one? Is `qa` less stable than `staging`? |
| **Version × environment matrix** | One glance at which combinations are red |
| Pass rate and failed tests over time by version | Did 5.1 regress, or did the suite get flakier? |
| Top failing tests by version | Failing on one version = regression; failing everywhere = the test |
| Build duration by environment / version | Is one environment slower, and therefore more expensive? |

These panels need the `version`, `environment` (and `browser`) labels: map your Jenkins build parameters in `rules[].parameters` (see [Configuration](configuration.md#rules-what-kind-of-tests-is-this-job)). Without them the dashboard still loads; the breakdowns just have one bucket.

## Profiles: make each type feel different

The dashboards come from [`hack/gen_dashboards.py`](../hack/gen_dashboards.py), where a *profile* per type sets:

| | unit | integration | e2e | any other type |
|---|---|---|---|---|
| Section order | summary → tests → stages → versions | summary → **stages** → tests → versions | summary → tests → **versions** → stages | summary → tests → stages → versions |
| Pass-rate colours (green / orange) | ≥ 99% / ≥ 95% | ≥ 97% / ≥ 90% | ≥ 95% / ≥ 85% | ≥ 95% / ≥ 80% |
| Feedback-time target (p95) | 10 min | 30 min | 60 min | 30 min |
| Extra | | | pass rate by browser | |

## Adding your own test types

The type of a job is whatever the `type:` of your [rule](configuration.md#rules-what-kind-of-tests-is-this-job) says (`performance`, `smoke`, `accessibility`...). Generate a dashboard for each:

```bash
python3 hack/gen_dashboards.py --types unit,integration,e2e,performance,smoke
```

Types without a profile get the default one; to tune thresholds or ordering add an entry to `PROFILES` in the script. The generator rewrites `dashboards/testops-*.json` (and removes stale ones); CI fails if the committed JSON differs from the generator output.

## Using them

**Import:** *Dashboards → New → Import → Upload JSON file*, or mount the folder with the provisioning file in [`deploy/grafana/provisioning/dashboards`](../deploy/grafana/provisioning/dashboards/dashboards.yml). Pick your Prometheus in the **Data source** drop-down. The *Test types* menu at the top of every dashboard jumps between them.

**Customise:** edit in Grafana as usual, or change the generator and run `make dashboards`. Other custom labels (`team`, `project`...) are available in every query: add a variable with `label_values(testops_builds_total{type="e2e"}, team)` and include it in the `F` filter of the generator.

**Alerts** that go with these dashboards live in [`alerts/testops.rules.yml`](../alerts/testops.rules.yml): low pass rate, failed last build, flaky or repeatedly failing tests, stale pipelines, duration regressions and exporter health. They are labelled per job and type, so you can route e2e alerts to a different channel than unit alerts.
