# Tech stack explained

A guided tour of every technology in this project, written for someone who knows testing and CI but is new to observability. Each section ends with **where to see it in this repo**, so you can read the real code next to the explanation.

```mermaid
flowchart LR
    Jenkins -->|REST + JSON| Exporter["Exporter<br/>(Go)"]
    Exporter -->|"/metrics<br/>OpenMetrics text"| Prometheus
    Prometheus -->|PromQL| Grafana
    Prometheus -->|alert rules| Alertmanager
    Docker["Docker Compose"] -.runs all of it.- Exporter
```

## 1. TestOps and Quality Engineering in one paragraph

**TestOps** treats tests like a production system: you do not only *run* them, you *operate* them. That means measuring how reliable the suite is (pass rate, **flaky tests**), how long it takes (feedback time, slow tests, pipeline stages) and on what it ran (product **version**, **environment**). Those numbers let a team of SDETs/QEs decide where to invest: fix the ten tests that cause 60% of the red builds, split the 40-minute stage, notice that version 5.1 only fails in `qa`.

| Term | Meaning here |
|---|---|
| Flaky test | Gives different results for the same code. Erodes trust: people re-run instead of investigating. |
| Pass rate | passed / (passed + failed). Skipped tests are left out. |
| Build result | `SUCCESS`, `UNSTABLE` (build ran, tests failed), `FAILURE` (build broke), `ABORTED`. |
| Test type | unit, integration, e2e, contract... whatever *you* call it in `rules:`. |
| Feedback time | How long until a developer learns the result: queue + stages. |

## 2. Metrics, the Prometheus way

[Prometheus](https://prometheus.io/) stores **time series**: a metric name plus labels, sampled over time.

```
testops_tests_total{jenkins_job="shop/e2e/nightly", type="e2e", version="5.1.0", status="failed"}  42
└───── name ──────┘ └──────────────────────── labels ───────────────────────────────────────────┘ value
```

Prometheus **pulls** (`scrapes`) the text at `/metrics` every few seconds. The exporter's only job is to make that page truthful. There are three metric types, and choosing the right one is the core design skill:

| Type | Behaviour | Example in this project | Typical question |
|---|---|---|---|
| **Counter** | Only goes up (resets on restart) | `testops_builds_total`, `testops_test_failures_total` | "How many failures in the last 7 days?" → `increase(x[7d])` |
| **Gauge** | Goes up and down | `testops_last_build_tests`, `testops_builds_running` | "What is the value *now*?" |
| **Histogram** | Counts observations into buckets | `testops_build_duration_seconds`, `testops_stage_duration_seconds` | "What is the p95 build time?" → `histogram_quantile` |

> **Why not just export "last build" gauges?** That was the old design: `jenkins_build_test_count{buildid="1234"}`. A gauge about one build cannot answer "how many failures this week" and every build creates a new series forever. Counters and histograms are *aggregatable over any time window*, which is exactly what dashboards need.

**Labels are dimensions.** `type`, `version`, `environment`... let you slice the same metric many ways. But every distinct label combination is a separate series stored forever, so labels must have **few possible values**. Build numbers, commit hashes and timestamps do not belong in labels (the exception is `testops_last_build_info`, which is replaced on every build). This is called the *cardinality* problem; see [Cardinality budget](architecture.md#cardinality-budget).

**OpenMetrics** is the standardised evolution of the Prometheus text format; the exporter serves both. Because it is a standard, the same endpoint works with Prometheus, VictoriaMetrics, Grafana Mimir/Alloy and the OpenTelemetry Collector.

*See it in the repo:* [`internal/collector/metrics.go`](../internal/collector/metrics.go) defines every metric and its type; [`metrics.md`](metrics.md) documents them.

## 3. PromQL patterns used in the dashboards

[PromQL](https://prometheus.io/docs/prometheus/latest/querying/basics/) is Prometheus' query language. The dashboards are made of only a handful of patterns; learn these and you can read (and write) all of them.

### `increase(counter[window])`: how much did it grow?

```promql
sum(increase(testops_tests_total{status="failed"}[7d]))
```
Failed test executions in the last 7 days. `[7d]` is a *range selector*; Prometheus handles counter resets for you. In Grafana, `[$__range]` means "the time range selected in the dashboard" and `[$__rate_interval]` "a window suited to the zoom level".

### `sum by (label)(...)`: group

```promql
sum by (type)(increase(testops_tests_total{status="failed"}[1d]))
```
One line per test type. Remove `by (...)` to collapse everything into one number.

### Dividing two aggregates: ratios

```promql
sum(increase(testops_tests_total{status="passed"}[1d]))
  /
sum(increase(testops_tests_total{status=~"passed|failed"}[1d]))
```
The **pass rate**. `=~` is a regex match. Both sides have the same labels after `sum by`, so Prometheus pairs them automatically.

### `histogram_quantile`: percentiles from histograms

```promql
histogram_quantile(0.95, sum by (le, jenkins_job)(increase(testops_build_duration_seconds_bucket[1d])))
```
"95% of builds of each job finish faster than this". A histogram is exported as `_bucket{le="300"}` (builds ≤ 300 s), `_sum` and `_count`. The average is `_sum / _count`; percentiles are *estimated* from buckets, so the bucket boundaries (`buckets:` in the config) matter.

### `topk(n, ...)`: leaderboards

```promql
topk(20, sum by (jenkins_job, class, test)(increase(testops_test_flaky_transitions_total[$__range])) > 0)
```
The *Top 20 flaky tests* table. The `> 0` filter drops zeros; `topk` keeps the 20 largest.

### `offset`: compare with the past

```promql
histogram_quantile(0.95, ... [1d]) > 1.5 * histogram_quantile(0.95, ... [7d] offset 1d)
```
"Yesterday's p95 is 50% above the previous week's": the *BuildDurationRegression* alert in [`alerts/testops.rules.yml`](../alerts/testops.rules.yml).

> **Counters start when the exporter starts.** Prometheus only sees *growth*, so history begins at the first scrape. That is why the demo needs a few minutes before the charts look alive.

## 4. Grafana: dashboards as code

[Grafana](https://grafana.com/) turns PromQL into panels. This project uses it in three ways worth learning:

- **Provisioning**: Grafana loads dashboards and the data source from files at start-up ([`deploy/grafana/provisioning/`](../deploy/grafana/provisioning)). Nothing is clicked together by hand, so the setup is repeatable.
- **Variables**: the drop-downs at the top (`Job`, `Version`, `Environment`, `Stage`) are PromQL queries (`label_values(...)`) that feed every panel as `$jenkins_job`, `$version`... They use `allValue: ".*"`, so a panel works even if you did not configure the `version` label.
- **Transformations**: tables are raw query results reshaped in the UI (rename, hide, reorder columns, pivot a *version × environment* matrix).

The dashboard JSON is verbose, so [`hack/gen_dashboards.py`](../hack/gen_dashboards.py) *generates* it: one dashboard per test type, from shared sections, plus a hidden `type` variable that pins each dashboard to its type. CI fails if the committed JSON differs from the generator output. See [Dashboards](dashboards.md) for what each one answers.

## 5. The exporter: Go

Why Go: static binary, tiny container, first-class Prometheus client library, cheap concurrency. What to read:

| Concept | Where |
|---|---|
| Official client, own registry (no global state) | `internal/collector/metrics.go` |
| Concurrency: a pool of workers, one job at a time per worker | `Collector.Poll` in `poller.go` |
| `context` for graceful shutdown and timeouts | `cmd/jenkins-testops-exporter/main.go` |
| `log/slog` structured logs | `main.go`, `poller.go` |
| Config validation that fails fast (unknown YAML fields are errors) | `internal/config/config.go` |
| Tests against a fake HTTP server (`httptest`) | `internal/collector/poller_test.go` |

Runtime dependencies are only `prometheus/client_golang` and `yaml.v3`; the Jenkins client is plain `net/http` + `encoding/json`.

## 6. Jenkins data sources

| Endpoint | Gives | Needs |
|---|---|---|
| `/api/json?tree=jobs[...]` | Job tree (folders, multibranch) | Nothing |
| `{job}/api/json?tree=builds[...]` | Builds, result, duration, **parameters**, Git revision | Nothing (Git plugin for the revision) |
| `{build}/testReport/api/json` | JUnit/xUnit test cases | [JUnit plugin](https://plugins.jenkins.io/junit/) (`junit` step in your pipeline) |
| `{build}/wfapi/describe` | Pipeline stages and queue time | [Pipeline Stage View](https://plugins.jenkins.io/pipeline-stage-view/) |

The `tree=` parameter asks Jenkins for only the listed fields, which keeps responses small even for builds with tens of thousands of tests.

## 7. Docker and Compose

- [`Dockerfile`](../Dockerfile): multi-stage build. A Go image compiles two static binaries; the final image is `distroless/static`, with no shell and running as non-root, about 11 MB.
- [`deploy/docker-compose.yml`](../deploy/docker-compose.yml): the whole system in one command. Four services on a private network: fake Jenkins → exporter → Prometheus → Grafana.

## 8. Testing strategy

| Layer | How |
|---|---|
| Config parsing and rules | Table tests, no I/O (`internal/config`) |
| Counting logic, flaky detection, restarts, caps | Real collector against the **fake Jenkins** over HTTP (`internal/collector`) |
| Dashboards and alerts | Generated and validated in CI (`promtool check rules`, JSON regeneration diff) |
| Whole system | `docker compose up`; the screenshots in these docs are produced by `hack/capture_media.py` from that demo |

## Where to go from here

- Official tutorials: [Prometheus overview](https://prometheus.io/docs/introduction/overview/), [PromQL basics](https://prometheus.io/docs/prometheus/latest/querying/basics/), [Grafana provisioning](https://grafana.com/docs/grafana/latest/administration/provisioning/).
- Related reading that inspired this project: Grafana Labs on [reducing flaky tests with Prometheus and Loki](https://grafana.com/blog/2023/02/09/how-we-reduced-flaky-tests-using-grafana-prometheus-grafana-loki-and-drone-ci), and the [Jenkins OpenTelemetry plugin](https://plugins.jenkins.io/opentelemetry) for traces of builds.
- Next: [Architecture](architecture.md), [Metrics reference](metrics.md).
