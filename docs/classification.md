# Test verdicts: flaky, regression, fixed, environmental

A failing test can mean very different things, and each one asks for a different reaction:

| Verdict | What it means | What to do |
|---|---|---|
| **flaky** | It gives different results for the same code | Fix it or quarantine it; do not block releases on it |
| **regression** | It fails build after build since some build | Somebody broke something: find the change |
| **fixed** | It failed before and is healthy now | Nothing; it disappears from the lists by itself |
| **environmental** | It fails in every build | A dead test or a broken environment: delete it or repair the environment |
| **ambiguous** | The rules cannot tell yet | Wait a few builds, or hand it to something smarter (see [the ambiguous ones](#the-ambiguous-ones)) |

The exporter decides this for **every test that has failed at least once**, after each build, from the recent history of that test. Every verdict has a **flakiness score** from 0 (not flaky) to 1 (flaky) and an **explanation**.

It is on by default. Where to see it:

- **Metrics**: `testops_test_classification{pattern, reason}` and `testops_test_flakiness_score` ([reference](metrics.md#tests-verdicts)).
- **API**: `GET /api/v1/tests` returns every verdict with the explanation and the history it was based on ([below](#the-api)).
- **Dashboards**: *Tests by verdict* and *What is wrong with each test?*, in the tests section of every type dashboard.
- **Alerts**: `TestRegressionOpen` and `TestAlwaysFailing`.

## How it decides

The input is the **history** of the test: one entry per build in which it ran, oldest first, with *pass or fail* and the *code revision* of the build. The rules run **in this order** and the first that matches wins. Thresholds are in builds and configurable ([below](#configuration)).

| # | Rule | Verdict | Reason code | Score |
|---|---|---|---|---|
| 0 | No failure left in the window | fixed (and forgotten) | `healed_window` | 0 |
| 1 | Failed in **all** builds, at least `environmental_min_builds` (10) | environmental | `always_failing` | 0 |
| 2 | Passing for the last `fixed_after` (20) builds | fixed | `healed` | 0 |
| 2b | At least `infra_min_failures` (3) failures and `infra_share` (80%) of them have an **infrastructure error** in their message (timeout, connection refused, out of memory...) | environmental | `infra_errors` | 0 |
| 3 | Failing for the last `regression_min_streak` (3) builds or more, and it never flipped on identical code | regression | `active_regression` | 0.05 |
| 4 | Flipped between pass and fail **on the same code revision** (once / twice or more) | flaky | `same_revision_flip` | 0.95 / 1 |
| 5 | Flipped `flaky_min_flips` (3) times or more, across revisions or without revision data | flaky | `oscillation` | 0.85 |
| 6 | Passing now, one burst of failures, and the first pass came with a **new revision** | fixed | `fixed_by_new_revision` | 0 |
| 7 | Passing now, failure rate below `sporadic_max_rate` (30%) | flaky | `sporadic` | 0.7 |
| 8 | Passing now, longest burst of at most `cluster_max_streak` (6) failures | flaky | `cluster` | 0.6 |
| 9 | Passing now, a longer burst that is over | fixed | `fixed_regression` | 0 |
| 10 | Failing now with several flips in its past | ambiguous | `mixed` | 0.5 |
| 11 | Failing now, just started | ambiguous | `too_early` | 0.5 |

Why the order matters, with real situations (`P` = pass, `F` = fail, one letter per build):

| History | Revisions | Verdict | Why |
|---|---|---|---|
| `PPPPPPF` | all `a` | flaky 0.95 | It passed and then failed on the **same code**. Nothing but chance can explain it |
| `PPPFFFF` | `a a a b b b b` | regression | It started failing exactly when the code changed to `b`, and keeps failing |
| `PPPPFFF` | all `a` | flaky 0.95 | Looks like a regression (three failures in a row), but the code never changed: the same code gave two different results. Rule 3 only applies when there was no flip on identical code, so rule 4 decides |
| `PPFFFPP` | `a a b b b c c` | fixed | One burst that started and ended with a code change: a bug introduced and then fixed |
| `PPFFFPP` | unknown | flaky 0.6 | Same shape, but without revision data a fix cannot be told from a flake, so it is reported as a cluster |
| `FFFFFFFFFFFF` | any | environmental | Never passed in 12 builds |
| `PFPFP` | unknown | flaky 0.85 | Flips four times |

Three consequences worth knowing:

1. **Revisions make it better, not required.** A revision comes from the Git plugin data of the build, or from the build parameter named by `tests.revision_param`. Without any, the exporter falls back to counting flips and bursts, and says so in the `reason_code` (`oscillation`, `sporadic`, `cluster`).
2. **It is a heuristic.** The score says how flaky the test *looks*, not that it is proven. Rules 7 and 8 mark as flaky a test that failed and then recovered without a code change, which is what a flake looks like but also what a repaired environment looks like.
3. **A verdict is not sticky.** It is recomputed after every build, so a test goes from regression to fixed to nothing without any action.

## Where the history comes from

- A test gets a history **from its first failure** (this is also why per-test series are bounded, see [cardinality](architecture.md#cardinality-budget)). A test that never failed has no verdict.
- Builds the exporter saw **before** that failure are known to have passed, so they are filled in as passes (up to the window). The one right before inherits the revision of the previous build, which is what lets a first failure on unchanged code count as a flip.
- The window is the last `window` (50) builds in which the test ran. When it holds no failure any more, the test heals completely: the verdict and its series are removed.
- A test that stops appearing in reports (deleted or renamed) is forgotten after one more window.
- History is **persisted in `collector.state_file`**. Without it, a restart starts every history from scratch.

## Configuration

```yaml
tests:
  classification:
    enabled: true
    window: 50                  # builds of history kept per test
    fixed_after: 20             # passes in a row after which old failures count as healed
    regression_min_streak: 3    # failures in a row that make a regression
    flaky_min_flips: 3          # pass/fail flips that make a test flaky without revision data
    cluster_max_streak: 6       # longest burst still seen as a flaky cluster
    sporadic_max_rate: 0.3      # failure rate under which isolated failures are "sporadic"
    environmental_min_builds: 10   # builds needed to call an always-failing test environmental
```

Rules of thumb: nightly jobs have few builds, so lower `window`, `fixed_after` and `environmental_min_builds` (a window of 20 with `fixed_after: 8` is reasonable for a daily job). Jobs triggered on every commit have many builds per day, and the defaults fit them. `fixed_after` and `environmental_min_builds` cannot exceed `window`.

Memory: at most `tests.max_series` tests, each with up to `window` outcomes.

## The API

`GET /api/v1/tests` on the exporter port. Read-only, no authentication, same exposure as `/metrics`.

| Parameter | Meaning |
|---|---|
| `pattern` | Comma-separated verdicts: `flaky,regression,fixed,environmental,ambiguous` |
| `job`, `type` | Exact match on the Jenkins job and the test type |
| `min_score` | Only tests with a flakiness score of at least this (0 to 1) |
| `limit` | Default 1000, maximum 10000. Results are ordered most flaky first |
| `history=0` | Leave out the outcomes and revisions (smaller responses) |

```bash
curl -s 'http://localhost:9118/api/v1/tests?pattern=flaky&limit=1'
```

```json
{
  "generated_at": "2026-12-20T18:30:00Z",
  "count": 1,
  "tests": [{
    "jenkins_job": "shop/e2e/nightly",
    "type": "e2e",
    "labels": {"environment": "qa", "version": "5.2.0-rc1"},
    "class": "e2e.web.SearchTest",
    "test": "testSearch03",
    "pattern": "flaky",
    "score": 0.95,
    "reason_code": "same_revision_flip",
    "reason": "Flipped between pass and fail 1 time(s) on the same code revision.",
    "stats": {"builds": 50, "failures": 4, "failure_rate": 0.08, "transitions": 5,
              "same_revision_flips": 1, "fail_streak": 0, "pass_streak": 3, "max_fail_streak": 2},
    "history": "PPPPP…PFFPPP",
    "revisions": ["a1b2…", "a1b2…", "…"]
  }]
}
```

`labels` are the custom labels (version, environment...) of the last build in which the test ran. `history` has one letter per build and `revisions` one entry per letter (empty when unknown). Invalid parameters answer `400`; with `tests.classification.enabled: false` the endpoint answers `404`.

## PromQL

```promql
# How many failing tests are in each verdict
count by (pattern)(testops_test_classification)

# The most flaky tests right now
topk(10, testops_test_flakiness_score)

# Regressions that are still open, per job
count by (jenkins_job)(testops_test_classification{pattern="regression"})
```

## The ambiguous ones

`ambiguous` means *the rules do not know*: a test that just started failing, or one with a mixed past. Most settle themselves after a few builds. For the rest, the exporter exposes the history through the API so that something else can think about it.

[`jenkins-flaky-tests-detector`](https://github.com/srbarrios/jenkins-flaky-tests-detector) (v2 and later) does exactly that: it reads `/api/v1/tests`, keeps the exporter's verdicts as they are, and asks an LLM only about the ambiguous ones. You do not need it for anything above.

## Differences from the original detector rules

These rules started as the deterministic part of the first version of `jenkins-flaky-tests-detector`, which read hourly samples from Prometheus. Moving them into the exporter changed some things on purpose:

| | Detector v1 (Prometheus samples) | Exporter |
|---|---|---|
| Input | One sample per hour, gaps assumed to be passes | One entry per **build**, exact |
| Code revision | Not available | Used: same-revision flips are the strongest signal, and a burst that ended with a new revision is a **fix**, not a flake |
| Thresholds | "48 steps" meant hours | Builds, configurable |
| Cluster / sporadic scores | 0.9 / 0.95 | 0.6 / 0.7, because without a code-change signal they are weaker evidence |
| Always failing | Any 100% failure rate | At least `environmental_min_builds` builds, so a brand new failure is not "environmental" |
| Unresolved cases | Reported as `UNKNOWN` | `ambiguous`, with the history available through the API |

## Limits

- Verdicts exist only for tests that have **failed since the exporter started tracking them**. A test that failed last month, from before the exporter ran, is invisible until it fails again.
- Retries inside one build (`rerunFailingTestsCount`, `--reruns`) are not visible in the Jenkins report, so flakiness is inferred between builds.
- Without revision data the exporter cannot tell "fixed by a code change" from "got lucky".
- A renamed test looks like a fixed test and a new one.
