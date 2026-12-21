# Development guide

## Prerequisites

Go (see `go.mod`), Docker with Compose v2 for the demo, Python 3 for the dashboard generator. Nothing else.

```bash
make test         # go test -race ./...
make build        # bin/jenkins-testops-exporter
make demo         # fake Jenkins + exporter + Prometheus + Grafana on http://localhost:3000
make dashboards   # regenerate dashboards/*.json (python3 hack/gen_dashboards.py --types ... for other types)
make real-jenkins # throwaway real Jenkins + seeded builds, to try the exporter against the genuine API
make rules        # promtool check rules
```

## Try it without Jenkins

```bash
docker compose -f deploy/docker-compose.yml up --build
```

| URL | What |
|---|---|
| http://localhost:3000 | Grafana (anonymous admin, **TestOps** folder) |
| http://localhost:9090 | Prometheus (try the queries from [metrics.md](metrics.md#query-cookbook)) |
| http://localhost:9118/metrics | Raw exporter output |

The fake Jenkins ([`internal/fakejenkins`](../internal/fakejenkins)) creates a build for every job every 10 seconds, with a few notorious flaky tests, regressions that stay broken for a few builds, slow tests, several versions and environments. Give it 5–10 minutes before judging the charts: counters only show growth after the first scrape.

## Regenerating screenshots and the demo video

```bash
pip install playwright && playwright install chromium
python3 hack/capture_media.py --grafana http://localhost:3000 --range 15m   # docs/img/<type>-<section>.png, docs/media/tour.webm
hack/make_gif.sh                                                # needs ffmpeg: tour.mp4 + tour.gif
```

## Validation against a real Jenkins

The unit tests use a fake Jenkins, so there is also a reproducible check against the real thing (Jenkins LTS with Pipeline, JUnit, Git, Stage View and Folders plugins):

```bash
docker build -t realjenkins-test hack/real-jenkins
docker run -d --name rj -p 127.0.0.1:8081:8080 realjenkins-test
python3 hack/real-jenkins/seed.py          # creates shop/e2e-nightly and runs 5 builds with real JUnit XML
```

Point the exporter at `http://localhost:8081` with a rule such as `{match: "e2e", type: e2e, parameters: {VERSION: version, ENVIRONMENT: environment}}` and `tests: {revision_param: REV}`. The five builds are designed so the expected result is known: `testLogin` flips twice on revision `r1` (2 flaky transitions), passes after the code changes to `r2` (not counted), and `testCheckout` flips once on `r2`. `seed.py` documents the table of builds. Remove the container with `docker rm -f rj`.

The client is exercised against Jenkins 2.541.3: job-tree discovery through folders, build parameters, the JUnit `testReport` and the Stage View `wfapi`.

The signals added in v0.3 have their own seeder, run after `seed.py` (it needs `docker` to start an inbound agent, so run it where Docker is available, for example with `sudo`):

```bash
python3 hack/real-jenkins/seed_signals.py http://localhost:8081 --agent-docker
```

It creates a second node (`agent-1`), a job with a cron trigger, a job that starts another one (`build job:`), failures with timeout, connection and assertion messages, and a burst of builds that is larger than the executors, so the queue fills. With `build_labels: {agent: agent, cause: trigger}` the exporter should show builds on `agent-1` and `built-in`, triggers `user`, `timer` and `upstream`, causes `timeout`, `connection` and `assertion`, and `testops_jenkins_queue_items{state="waiting"}` above zero while the burst runs.

Two details of real Jenkins worth knowing when you write your own checks: Pipeline builds have no `builtOn` (and the `execNode` of declarative stages is empty), so the exporter reads the agent of a Pipeline build from the first `Running on <agent> in ...` line of its console log; and identical parameterised builds waiting in the queue are merged, so a queue test needs distinct parameters.

### A long run with realistic data

`hack/real-jenkins/soak.py` keeps a real Jenkins busy for hours, which is how the screenshots in `docs/img` are produced:

```bash
sudo python3 hack/real-jenkins/soak.py http://localhost:8081 --hours 4
```

It creates five Pipeline jobs (two unit, one integration, two end-to-end) plus an upstream job, three inbound agents and then, for the chosen time, starts builds with generated JUnit results: flaky tests with varied error messages, regressions that start with a new revision and are fixed later, a quarantined test that always fails, tests that fail only in one environment or version, reruns of red builds on the same revision, a cron job, bursts that fill the queue and an agent that goes offline from time to time. Run the exporter, Prometheus and Grafana next to it (see `deploy/`), wait, then capture with a time range that fits inside the run:

```bash
python3 hack/capture_media.py --grafana http://localhost:3000 --range 4h
```

## Releases

Pushing a version tag publishes a release (see [`release.yml`](../.github/workflows/release.yml)):

```bash
git tag v0.1.0 && git push origin v0.1.0
```

The workflow runs the tests, then GoReleaser attaches Linux, macOS and Windows binaries (amd64 and arm64) with `checksums.txt`, the example config, the alert rules and the dashboards to a GitHub release, with a changelog built from the commit messages (`feat:`, `fix:`). It also pushes a multi-arch container image to `ghcr.io/<owner>/<repo>`. To try the packaging locally without publishing: `docker run --rm -v "$PWD":/src -w /src goreleaser/goreleaser release --snapshot --clean --skip=publish`.

## How a change flows

| I want to... | Touch |
|---|---|
| Add a metric | Define it in `internal/collector/metrics.go`, fill it in `poller.go` (`ingest` / `applyTests`), add an assertion in `poller_test.go`, document it in `docs/metrics.md` |
| Read one more Jenkins endpoint | `internal/jenkins/client.go`, and teach `internal/fakejenkins/server.go` to serve it |
| Add a config option | Struct + default + validation in `internal/config/config.go`, test in `config_test.go`, docs in `configuration.md` and `examples/config.yaml` |
| Add a panel | `hack/gen_dashboards.py`, then `make dashboards` |
| Make the demo more realistic | `internal/fakejenkins/demo.go` |

## Testing approach

`internal/collector/poller_test.go` starts the fake Jenkins in an `httptest.Server` and runs a real `Collector` against it, then reads the metrics registry. This exercises the HTTP client, the `tree=` queries, classification and counting together, and the tests describe behaviour rather than implementation:

- builds are counted once, however many polls happen
- flaky transitions only count on the same revision
- a restart with a state file does not double count
- a missing report (`404`) degrades gracefully
- the per-test series cap holds while aggregates stay exact

## Ideas for next steps

- Jenkins job/test annotations in Grafana (link a failing test to its build URL, a `build_url` data link).
- Optional OTLP output or trace correlation with the Jenkins OpenTelemetry plugin.
- Per-test history with Loki for stack traces (store `errorDetails` outside Prometheus).
- A Helm chart.
- Other CI back-ends behind the same metrics (GitHub Actions, GitLab CI): the metric model is not Jenkins-specific.
