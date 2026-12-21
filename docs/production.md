# Running it for real

## Prerequisites on the Jenkins side

| Need | For | If missing |
|---|---|---|
| A read-only user + API token | Everything | Anonymous access works only if Jenkins allows it |
| Your pipelines publish JUnit XML (`junit` step or equivalent) | Test metrics | No test series; build and stage metrics still work |
| [Pipeline Stage View](https://plugins.jenkins.io/pipeline-stage-view/) plugin | Stage and queue metrics | Those panels stay empty |
| **Overall/Read** (to read `/queue` and `/computer`) | Capacity metrics: queue, executors, offline agents | A `capacity` poll error is counted and the rest keeps working; or set `capacity.enabled: false` |
| Git plugin data on builds (or a revision build parameter) | Flaky detection with `flaky_mode: revision` | Use `flaky_mode: any` or `revision_param` |
| Build parameters named consistently (`VERSION`, `ENVIRONMENT`) | Version / environment dashboards | Add them to your jobs; any name works, you map it in `parameters` |

## Run it

**Container**

```bash
docker run -d --name testops-exporter -p 9118:9118 \
  -e JENKINS_TOKEN=... \
  -v $PWD/config.yaml:/etc/jenkins-testops-exporter/config.yaml:ro \
  -v testops-state:/var/lib/jenkins-testops-exporter \
  ghcr.io/srbarrios/jenkins-testops-exporter:v0.3.1   # linux/amd64 and linux/arm64; pin a version
```

**Binary + systemd**

```ini
# /etc/systemd/system/jenkins-testops-exporter.service
[Service]
ExecStart=/usr/local/bin/jenkins-testops-exporter -config /etc/jenkins-testops-exporter/config.yaml
EnvironmentFile=/etc/jenkins-testops-exporter/env     # JENKINS_TOKEN=...
StateDirectory=jenkins-testops-exporter                # /var/lib/jenkins-testops-exporter
DynamicUser=yes
Restart=on-failure
```

**Kubernetes** (with the Prometheus Operator):

```yaml
apiVersion: monitoring.coreos.com/v1
kind: ServiceMonitor
metadata: {name: jenkins-testops-exporter}
spec:
  selector: {matchLabels: {app: jenkins-testops-exporter}}
  endpoints: [{port: metrics, interval: 30s}]
```

**Prometheus**

```yaml
scrape_configs:
  - job_name: jenkins-testops-exporter
    scrape_interval: 30s
    static_configs: [{targets: ["exporter-host:9118"]}]
rule_files: [alerts/testops.rules.yml]
```

A scrape interval at or below `poll_interval` is plenty; the data only changes when builds finish.

## Sizing and cardinality

- **Series count** grows with jobs × label combinations × (results, statuses and stages), plus three series per tracked test and label combination. Measure it: `count({__name__=~"testops_.*"})`. The demo (4 jobs) exports about 2,500.
- Keep label values **bounded**. A `version` parameter with 20 releases per year is fine; a free-text parameter or a commit hash is not. If a label explodes, remove its mapping from `parameters`.
- `tests.max_series` is your safety net. Watch `testops_exporter_dropped_series_total`: if it grows, either a suite is failing massively (fix that first) or you need a higher cap.
- **API load**: one request per job per poll (the build list), plus two per *new* build (test report and stage view). Discovery walks the folder tree once per poll. Responses use Jenkins' `tree=` filtering. Raise `poll_interval` for very large installations and prefer `discovery.jobs` over walking the whole tree.
- Memory: the exporter keeps, per job, the set of tests that failed in its last build, plus the tracked-test set (capped by `tests.max_series`) and, for each tracked test, up to `tests.classification.window` (50) outcomes with their revision. With the default cap that is at most a few hundred thousand small entries; the state file stores them compactly.

## Security

- Use a dedicated user with **Overall/Read** and **Job/Read** only, and an API token (never a password).
- Pass the token through `${JENKINS_TOKEN}`, a secret manager or a Kubernetes secret, never commit it.
- Keep `insecure_skip_verify` off; trust a private CA with `ca_file`.
- The exporter exposes no write operations. `/metrics` and `/api/v1/tests` have no authentication; restrict them at the network level or behind a reverse proxy. The API shows test names, job names, labels and code revisions, which is the same information as the metrics plus the revisions.
- Test and class names become label values, so do not put secrets in test names.

## Operating it

| Symptom | Likely cause and fix |
|---|---|
| `/-/ready` returns 503 | First poll still running (large Jenkins) |
| No `testops_*` series | Check logs with `-log.level=debug`; wrong URL or credentials produce `401/403` |
| `testops_exporter_last_poll_success == 0` | Some job failed; the log names it. Other jobs are still updated |
| Test panels empty, build panels fine | Jobs do not publish JUnit results, or `testReport` is under a different step |
| Stage panels empty | Pipeline Stage View not installed or freestyle jobs |
| Version/environment panels have one bucket | Parameters not mapped in `rules[].parameters`, or the parameter names differ (they are case-sensitive) |
| Counters jumped after a restart | `state_file` not configured, so up to `initial_backfill` builds were re-counted |
| Pass rate looks wrong right after deployment | Counters start at the first scrape; give it a few builds |
| `increase()` shows decimals (3.35 failures) | Prometheus extrapolates `increase()` over the window; dashboards round it, or use `round()` |

## Known limits

- Test results come from the Jenkins JUnit report. Retries inside a single build (`rerunFailingTestsCount`, pytest `--reruns`) are not distinguishable there, so flakiness is inferred between builds on the same revision.
- Matrix and aggregated builds: the client also reads `childReports`, but this path has had less testing than plain pipelines.
- Only completed builds are counted; a build that is still running appears in `testops_builds_running`.
- History begins when the exporter starts: it cannot reconstruct how counters would have looked before. (Backfill of old builds is bounded by `initial_backfill`.)
