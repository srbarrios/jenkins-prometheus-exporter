# jenkins-testops-exporter

**TestOps metrics for Jenkins pipelines.** Find your flakiest, slowest and most-failing tests, see where pipeline time goes, and know which product versions and environments are healthy, with **one Grafana dashboard per type of test** (unit, integration, e2e...). Built on Prometheus and Grafana; try it in one command.

![Tour of the dashboards](docs/media/tour.gif)

<p align="center">
  <a href="docs/media/tour.mp4">▶ Watch the full tour (video)</a> ·
  <a href="docs/architecture.md">Architecture</a> ·
  <a href="docs/tech-stack.md">Learn the tech stack</a> ·
  <a href="docs/metrics.md">Metrics</a> ·
  <a href="docs/configuration.md">Configuration</a>
</p>

## Why

Jenkins already tells you *whether a build passed*. A QE or SDET team needs to know much more:

- Which tests fail **for no reason** (flaky) and eat the team's time?
- Which tests are the **slowest**, and which pipeline stage dominates the feedback time?
- Did version `5.1` get **less reliable** than `5.0`? Is `qa` flakier than `staging`?
- Is the **unit** suite healthy but the **e2e** suite rotting?

This exporter reads that information from Jenkins (JUnit reports, pipeline stages, build parameters) and publishes it as standard Prometheus metrics, with ready-made dashboards and alerts. **It is generic:** you describe your test types and labels with a few regex rules, so it fits any naming convention, and nothing has to change in your pipelines.

## Try it in 2 minutes (no Jenkins needed)

A simulated Jenkins generates realistic builds so you can explore everything first.

```bash
git clone https://github.com/srbarrios/jenkins-testops-exporter
cd jenkins-testops-exporter
docker compose -f deploy/docker-compose.yml up --build
```

Open **http://localhost:3000**. Give it 5–10 minutes: counters only show growth after the first scrape, so the charts fill in as builds arrive.

## Use it with your Jenkins

```yaml
# config.yaml
jenkins:
  url: https://jenkins.example.com
  user: qe-bot
  token: ${JENKINS_TOKEN}

rules:                                    # first match wins
  - match: '(?i)e2e'                      # regex on the full job name
    type: e2e
    parameters: {VERSION: version, ENVIRONMENT: environment}   # build parameters -> labels
  - match: '(?i)integration'
    type: integration
  - match: '(?i)unit'
    type: unit
```

```bash
docker run -d -p 9118:9118 -e JENKINS_TOKEN=... \
  -v $PWD/config.yaml:/etc/jenkins-testops-exporter/config.yaml:ro \
  ghcr.io/srbarrios/jenkins-testops-exporter:v0.3.1
```

Then add the scrape target to Prometheus and import the JSON files from [`dashboards/`](dashboards) into Grafana. Requirements on the Jenkins side: pipelines that publish JUnit results, and the *Pipeline Stage View* plugin for stage timings. Full guide: [Configuration](docs/configuration.md) · [Running it for real](docs/production.md).

## One dashboard per test type

Unit, integration and e2e suites run on different schedules and are reviewed by different people, so they are never mixed. Every type gets a complete dashboard that only shows that type; a **Home** page summarises them and links to each.

![Home](docs/img/home.png)

Each type dashboard has four sections: **health**, **flaky / failing / slow tests**, **pipeline stages** and **versions & environments**. The order and the thresholds follow the nature of the type: integration puts stage timings first (environment start-up), e2e puts flaky tests first and adds browsers. Your own types (`performance`, `smoke`...) are one command away: `python3 hack/gen_dashboards.py --types unit,e2e,performance`.

| Section | Answers | Highlights |
|---|---|---|
| Health | Is this suite healthy? | Pass rate, green builds, build duration p50/p95 against a feedback-time target, last build of every job, stale pipelines |
| Tests | What should we fix next? | **Verdict per test** (flaky, regression, fixed, environmental, ambiguous), **top flaky tests**, **top failed tests**, failure ratio, **slowest tests**, failures over time |
| Pipeline stages | Where does the time go? | Stage duration (average, p95), breakdown of the last build, stage failure rate, queue time, build-duration heatmap |
| Versions & environments | Where does it fail? | Pass rate by version/environment, **version × environment matrix**, top failing tests per version |

![E2E tests: flaky, failing and slow](docs/img/e2e-tests.png)

Plus [Prometheus alert rules](alerts/testops.rules.yml): low pass rate, failed last build, flaky or repeatedly failing tests, stale pipelines, duration and stage regressions, exporter health. More in [Dashboards](docs/dashboards.md).

## How it works

```mermaid
flowchart LR
    J[("Jenkins<br/>JUnit · stages · params")] -- "REST/JSON, read-only" --> E["jenkins-testops-exporter<br/>(Go)"]
    E -- "/metrics<br/>OpenMetrics" --> P["Prometheus"]
    P --> G["Grafana<br/>1 dashboard per test type"]
    P --> A["Alert rules"]
```

- **Pull model**: no plugin, no Jenkinsfile changes. The exporter polls the Jenkins API, counts each finished build **exactly once** and keeps cardinality bounded.
- **Right metric types**: counters and histograms (so `increase()`, `rate()` and percentiles work over any window) instead of per-build gauges.
- **Test verdicts**: every test that has failed is classified as **flaky**, **regression**, **fixed**, **environmental** or **ambiguous**, with a flakiness score and an explanation, as metrics and as a JSON API. A test that flips between pass and fail on the *same code revision* is flaky. Details in [Test verdicts](docs/classification.md).
- **Why, where and how fast**: failure causes from the error message (timeout, connection, assertion...), optional labels for the **agent** and the **trigger** of each build, queue and executor **capacity**, and **time to green** with reruns. See [Metrics](docs/metrics.md).
- **Generic classification**: unit, integration, e2e, contract, performance... whatever your regex rules say.

## Documentation

| Read this | If you want to |
|---|---|
| [Tech stack explained](docs/tech-stack.md) | **Learn** Prometheus metric types, PromQL, Grafana provisioning and how they are used here |
| [Architecture](docs/architecture.md) | Understand the design, the poll cycle, exactly-once counting, cardinality and trade-offs |
| [Test verdicts](docs/classification.md) | Learn how a test is judged flaky, regression, fixed or environmental, and use the `/api/v1/tests` endpoint |
| [Metrics reference](docs/metrics.md) | See every metric, label and a PromQL cookbook |
| [Configuration](docs/configuration.md) | Map your jobs, parameters and test types |
| [Dashboards](docs/dashboards.md) | Know what each panel answers, how types differ and how to add yours |
| [Running it for real](docs/production.md) | Deploy, secure, size and troubleshoot it |
| [Development guide](docs/development.md) | Run tests, extend it, validate against a real Jenkins, regenerate dashboards and screenshots |

## What this project demonstrates

Built as an end-to-end observability and quality-engineering piece:

- **Design**: a metric model for TestOps (counters, histograms, bounded cardinality), exactly-once ingestion, flaky-test heuristics.
- **Go**: concurrent poller, `context`, `log/slog`, official Prometheus client, table-driven and HTTP-level tests with `-race`.
- **Observability stack**: Prometheus (OpenMetrics, alert rules checked with `promtool`), Grafana dashboards generated as code with provisioning.
- **Delivery**: ~11 MB distroless container, Compose demo, GitHub Actions CI.
- **Testability**: a fake Jenkins that serves the same API (unit tests and self-contained demo) plus a reproducible run against a real Jenkins; screenshots and video generated automatically by scripts.

## Project status

Tested with unit tests against a simulated Jenkins and verified against a real Jenkins 2.541.3 (Pipeline, JUnit, Stage View: discovery, parameters, test reports, stages, queue and executors, agents, triggers, failure messages and recovery) ([how to repeat it](docs/development.md#validation-against-a-real-jenkins)). It has not run against a large production installation yet, and metric names may still change before a 1.0. Known limits are listed in [Running it for real](docs/production.md#known-limits).

## Origins

This repository started as an exporter that published per-build gauges (`jenkins_build_*`, one set of series per build), itself derived from [cavalheiro/jenkins-metrics](https://github.com/cavalheiro/jenkins-metrics). That model already supported useful dashboards for browsing builds: result trends, the tests that fail most, how long a test had been failing, stage timings and a table of recent builds. It was rewritten from scratch with a different goal (analysing test quality over time, and running for a long time without growing without bound), a new metric model and no backwards compatibility. The [mapping from the old metrics](docs/metrics.md#coming-from-the-previous-exporter) is documented, including what is shown differently now.

## License

See [LICENSE](LICENSE).
