# Architecture

This page explains **how the exporter works inside** and **why it is built this way**. If you only want to use it, start with the [README](../README.md); if you want to learn the underlying technologies (Prometheus, PromQL, Grafana...), read [Tech stack explained](tech-stack.md) next.

## The big picture

```mermaid
flowchart LR
    subgraph Jenkins
      J[("Jenkins<br/>jobs, builds,<br/>JUnit reports,<br/>pipeline stages")]
    end
    subgraph Exporter["jenkins-testops-exporter (this project)"]
      D["1. Discover jobs"] --> I["2. Ingest new builds<br/>(exactly once)"]
      I --> R[("Metrics registry<br/>counters · histograms · gauges")]
      I <--> S[("state.json<br/>optional")]
    end
    P["Prometheus<br/>scrape + alert rules"]
    G["Grafana<br/>1 dashboard per test type"]
    A["Alertmanager<br/>(optional)"]

    J -- "HTTP JSON API<br/>(read-only)" --> D
    J --> I
    R -- "GET /metrics" --> P
    P --> G
    P --> A
```

Three ideas shape everything:

1. **Pull, not push.** The exporter polls Jenkins and Prometheus scrapes the exporter. Nothing has to be installed or changed inside your pipelines. If it is down, Jenkins is unaffected.
2. **Count every build exactly once.** Prometheus counters only make sense if each build is added a single time, even across polls and restarts. Most of the code exists to guarantee that.
3. **Bounded cardinality.** A test suite can have 50,000 tests; a time series database cannot afford one series per test per label combination. Aggregates are cheap and always on; per-test series exist only for tests that *failed at least once*, and they are capped.

## Code map

| Path | Responsibility |
|---|---|
| `cmd/jenkins-testops-exporter` | Entry point: flags, HTTP server (`/metrics`, `/-/healthy`, `/-/ready`), graceful shutdown. |
| `internal/config` | YAML loading, `${ENV}` expansion, validation, **job classification rules** (regex → test type + labels). |
| `internal/jenkins` | Minimal read-only Jenkins client: job tree walk, builds, JUnit report, pipeline stages. Retries, TLS, auth. |
| `internal/collector` | The brain. `poller.go` (poll cycle and ingestion), `metrics.go` (metric definitions and the shared label schema), `state.go` (what was already counted). |
| `internal/fakejenkins` | A fake Jenkins used by the unit tests **and** by the demo. It generates realistic builds: flaky tests, regressions, several versions and environments. |
| `cmd/fake-jenkins` | Runs the fake Jenkins as a server for `docker compose`. |
| `dashboards/` + `hack/gen_dashboards.py` | The Grafana dashboards (JSON, one per test type plus a home page) and the Python script that generates them. |
| `alerts/` | Prometheus alerting rules. |
| `deploy/` | The self-contained demo: Compose file, Prometheus and Grafana provisioning. |

## One poll cycle

```mermaid
sequenceDiagram
    autonumber
    participant T as Timer (poll_interval)
    participant C as Collector
    participant J as Jenkins
    participant M as Metrics registry
    participant S as State

    T->>C: tick
    C->>J: GET /api/json (walk folders)
    J-->>C: leaf jobs
    Note over C: filter with discovery.include / exclude
    loop for each job (concurrency workers)
        C->>J: GET {job}/api/json?tree=builds[...]
        J-->>C: last N builds
        C->>S: LastBuild number?
        Note over C: pending = completed builds newer than LastBuild
        loop for each pending build, oldest first
            C->>J: GET {build}/testReport/api/json
            C->>J: GET {build}/wfapi/describe
            Note over C: fetch EVERYTHING first...
            C->>M: ...then update counters / histograms / gauges
            C->>S: LastBuild = n
        end
    end
    C->>S: save() (atomic rename)
```

### Why "fetch first, then update"

If the second request of a build failed after the first had already incremented a counter, the next poll would retry the build and count it twice. So `ingest()` performs all HTTP calls up front and only then touches the metrics; a failed build is simply retried later with nothing counted.

### Exactly-once counting and restarts

Each job remembers `LastBuild`, the highest build number already counted. A build is ingested only if its number is greater. With `collector.state_file` this memory survives restarts; without it, a restart re-ingests up to `initial_backfill` builds, which looks like a small jump in the counters (Prometheus treats the restart as a counter reset, so `rate()` and `increase()` stay sane).

The newest build also refreshes the **"last build" gauges** (`testops_last_build_*`, slowest tests, stage breakdown). These are *replaced* on every new build (the old series are deleted first) so they never accumulate.

## Job classification: the generic part

The exporter has no opinion about what your tests are called. You tell it, with ordered regex rules on the **full job name** (`folder/subfolder/job`):

```yaml
rules:
  - match: '^(?P<project>[^/]+)/e2e/'     # named groups become labels
    type: e2e                              # unit | integration | e2e | anything
    parameters: {VERSION: version, TARGET_ENV: environment}   # build parameter -> label
```

Every metric then carries `jenkins_job`, `type` and the labels you defined. Because the label set is the union of all rules and is fixed at start-up, every dashboard variable works for every metric. One pipeline that runs several kinds of tests can be split further by JUnit class name with `suites:` rules.

## Flaky test detection

A test is **flaky** when it gives different results for the *same code*. The exporter approximates this with data Jenkins already has:

| Build | Revision | Test result | What the exporter does |
|---|---|---|---|
| #1 | `abc` | fail | first sighting, nothing to compare |
| #2 | `abc` | pass | pass↔fail flip on the same revision → **+1 flaky transition** |
| #3 | `abc` | fail | flip again → **+1** |
| #4 | `def` | pass | flip, but the code changed → treated as a fix, **not counted** |

The revision comes from the Git plugin data of the build (or a build parameter, `tests.revision_param`). `tests.flaky_mode: any` counts every flip, useful for jobs without SCM data. **Limitation:** a test that is flaky but never re-run on the same revision cannot be proven flaky; retries inside one build (for example `rerunFailingTestsCount`) are not visible in Jenkins' report.

## Test verdicts

The counter above says *how often* a test flipped. The **verdict** says *what is wrong with it*: flaky, regression, fixed, environmental, or ambiguous, with a score and an explanation. It is computed after every build by `internal/classify`, a pure package (a list of outcomes in, a verdict out) with no knowledge of Jenkins or Prometheus.

```mermaid
flowchart LR
    R[Test report<br/>of a new build] --> H["History per test<br/>(pass/fail + revision,<br/>last N builds)"]
    H --> C["classify.Classify<br/>(ordered rules)"]
    C --> M["/metrics<br/>test_classification<br/>test_flakiness_score"]
    C --> A["/api/v1/tests<br/>verdict + explanation + history"]
```

Why a separate JSON endpoint: the explanation is free text and the history is a list, and neither belongs in Prometheus labels (unbounded values would break the cardinality budget). Metrics carry the bounded part (`pattern`, `reason` code, score) for dashboards and alerts; the API carries the rest. Details and every rule in [Test verdicts](classification.md).

## Cardinality budget

| Series | How many | Guard |
|---|---|---|
| Build, stage, aggregate test metrics | jobs × types × label values × (results/statuses/stages) | Only labels you define; avoid unbounded values (build ids, commit hashes) |
| `testops_test_failures_total`, `_runs_`, `_flaky_` | tests that **ever failed** × label values | `tests.max_series` (default 5000); overflow increments `testops_exporter_dropped_series_total` |
| `testops_test_duration_seconds` | `tests.top_slowest` × jobs | Fixed top-N, replaced on every build |
| Last-build gauges | one set per job | Deleted and recreated per build |

The demo (4 jobs, ~260 tests) exports about 2,500 series.

## Failure behaviour

| Situation | Result |
|---|---|
| Jenkins unreachable during discovery | Previous job list is reused; `testops_exporter_poll_errors_total{phase="discovery"}` increments |
| One job fails | The other jobs still run; `last_poll_success` becomes 0 |
| Build without JUnit report (`404`) | Build, stage and queue metrics still recorded; no test series |
| Job without Pipeline Stage View (`404`) | Test metrics still recorded; no stage series |
| Job removed from Jenkins | Its gauges are deleted; counters stay (they are history) |

## Design decisions

| Decision | Why | Alternative considered |
|---|---|---|
| Standalone exporter (pull) | Works with any Jenkins, no plugin or Jenkinsfile change, easy to adopt | A Jenkins plugin (couples to Jenkins versions); pushing from pipelines via Pushgateway (every team must edit pipelines) |
| Prometheus / OpenMetrics format | The de-facto standard; Grafana, Alertmanager, VictoriaMetrics, Mimir and the OpenTelemetry Collector (`prometheus` receiver) all speak it | Native OTLP: would need a collector anyway for most setups |
| Counters + histograms instead of "last build" gauges | Allows `rate()`, `increase()` and percentiles over any time window | The old exporter's per-build gauges: good for browsing builds, but series grow with every build and windows need extra queries |
| Own label `jenkins_job` | `job` is overwritten by Prometheus at scrape time (`exported_job`) | `honor_labels: true` would leak a configuration requirement to users |
| `net/http` + `encoding/json` instead of a Jenkins SDK | Four endpoints; fewer dependencies; full control of the `tree=` query to keep responses small | `gojenkins` |
| Fake Jenkins in the repo | Deterministic tests *and* a demo anybody can run in one command | Recorded fixtures (rot quickly), a real Jenkins in CI (slow, heavy) |
