#!/usr/bin/env python3
"""Generate the Grafana dashboards in dashboards/*.json.

The JSON files are committed so nobody needs Python to use them; this script
only exists to keep four dashboards consistent (same variables, same filters).
Run:  python3 hack/gen_dashboards.py [--types unit,integration,e2e,performance]
"""
import json
import os

OUT = os.path.join(os.path.dirname(__file__), "..", "dashboards")
DS = {"type": "prometheus", "uid": "${ds}"}

# Every metric carries these labels. version/environment come from build
# parameters mapped in the exporter config; when they are not configured the
# label is simply absent and `.*` still matches.
F = 'jenkins_job=~"$jenkins_job",type=~"$type",version=~"$version",environment=~"$environment"'


def m(name, extra=""):
    return "%s{%s%s}" % (name, F, ("," + extra) if extra else "")


# ----------------------------------------------------------------- variables
def var_ds():
    return {"type": "datasource", "name": "ds", "label": "Data source", "query": "prometheus", "current": {}}


def var_label(name, label, metric, depends=""):
    q = "label_values(%s%s, %s)" % (metric, ("{%s}" % depends) if depends else "", label)
    return {
        "type": "query", "name": name, "label": label.replace("_", " ").title() if name != "jenkins_job" else "Job",
        "datasource": DS, "query": {"query": q, "refId": "v"}, "definition": q,
        "refresh": 2, "sort": 1, "multi": True, "includeAll": True, "allValue": ".*",
        "current": {"selected": True, "text": ["All"], "value": ["$__all"]},
    }


def type_vars(t):
    """Variables of a per-type dashboard. `type` is a hidden constant, so every
    panel (which filters with type=~"$type") only sees this kind of test."""
    flt = 'type="%s"' % t
    job = flt + ',jenkins_job=~"$jenkins_job"'
    return [
        var_ds(),
        {"type": "constant", "name": "type", "label": "type", "query": t, "hide": 2,
         "current": {"text": t, "value": t}, "options": [{"selected": True, "text": t, "value": t}]},
        var_label("jenkins_job", "jenkins_job", "testops_builds_total", flt),
        var_label("version", "version", "testops_builds_total", job),
        var_label("environment", "environment", "testops_builds_total", job),
        var_label("stage", "stage", "testops_stage_runs_total", job),
    ]


# -------------------------------------------------------------------- panels
class Board:
    def __init__(self, uid, title, description, variables):
        self.d = {
            "uid": uid, "title": title, "description": description, "tags": ["testops", "jenkins"],
            "timezone": "browser", "schemaVersion": 39, "version": 1, "editable": True, "refresh": "1m",
            "time": {"from": "now-7d", "to": "now"}, "graphTooltip": 1,
            "templating": {"list": variables}, "annotations": {"list": []}, "panels": [],
            "links": [{"type": "dashboards", "title": "Test types", "tags": ["testops"], "asDropdown": True,
                       "includeVars": False, "keepTime": True, "icon": "external link"}],
        }
        self.y = 0
        self.pid = 1

    def row(self, title):
        self.d["panels"].append({"type": "row", "title": title, "id": self._id(), "collapsed": False,
                                 "gridPos": {"h": 1, "w": 24, "x": 0, "y": self.y}, "panels": []})
        self.y += 1

    def _id(self):
        self.pid += 1
        return self.pid

    def line(self, h, panels):
        """Place panels side by side; each is (width, panel_dict)."""
        x = 0
        for w, p in panels:
            p["gridPos"] = {"h": h, "w": w, "x": x, "y": self.y}
            p["id"] = self._id()
            p["datasource"] = DS
            self.d["panels"].append(p)
            x += w
        self.y += h

    def save(self, name):
        path = os.path.join(OUT, name)
        with open(path, "w") as f:
            json.dump(self.d, f, indent=2, sort_keys=False)
            f.write("\n")
        print("wrote", os.path.normpath(path))


def tgt(expr, legend="", ref="A", instant=False, fmt=None):
    t = {"refId": ref, "expr": expr, "legendFormat": legend}
    if instant:
        t.update({"instant": True, "range": False})
    else:
        t.update({"range": True})
    if fmt:
        t["format"] = fmt
    return t


def stat(title, expr, unit="short", desc="", thresholds=None, decimals=None, no_value="0"):
    steps = thresholds or [{"color": "blue", "value": None}]
    d = {"type": "stat", "title": title, "description": desc, "targets": [tgt(expr, instant=True)],
         "fieldConfig": {"defaults": {"unit": unit, "noValue": no_value, "color": {"mode": "thresholds"},
                                      "thresholds": {"mode": "absolute", "steps": steps}}, "overrides": []},
         "options": {"colorMode": "background", "graphMode": "none", "reduceOptions": {"calcs": ["lastNotNull"]}}}
    if decimals is not None:
        d["fieldConfig"]["defaults"]["decimals"] = decimals
    return d


RAG = [{"color": "red", "value": None}, {"color": "orange", "value": 0.8}, {"color": "green", "value": 0.95}]
GAR = [{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 5}]


def ts(title, targets, unit="short", desc="", bars=False, stack=False, minv=None, maxv=None, overrides=None, legend="list"):
    custom = {"drawStyle": "bars" if bars else "line", "lineWidth": 1, "fillOpacity": 60 if (bars or stack) else 10,
              "showPoints": "auto" if not bars else "never", "spanNulls": 3600000,
              "stacking": {"mode": "normal" if stack else "none", "group": "A"}}
    defaults = {"unit": unit, "custom": custom}
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    return {"type": "timeseries", "title": title, "description": desc, "targets": targets,
            "fieldConfig": {"defaults": defaults, "overrides": overrides or []},
            "options": {"legend": {"displayMode": legend, "placement": "bottom", "calcs": ["mean", "max"] if legend == "table" else []},
                        "tooltip": {"mode": "multi", "sort": "desc"}}}


def table(title, expr, rename=None, unit="short", desc="", hide=None, extra_overrides=None, sort_by="Value", matrix=None, minv=None, maxv=None, thresholds=None, order=None, decimals=None, no_value=None):
    rename = rename or {}
    exclude = {"Time": True, "__name__": True}
    for h in (hide or []):
        exclude[h] = True
    organize = {"excludeByName": exclude, "renameByName": rename}
    if order:
        organize["indexByName"] = {name: i for i, name in enumerate(order)}
    transforms = [{"id": "organize", "options": organize}]
    if matrix:
        transforms = [{"id": "groupingToMatrix", "options": matrix}]
    defaults = {"unit": unit, "custom": {"align": "auto", "cellOptions": {"type": "auto"}}}
    if decimals is not None:
        defaults["decimals"] = decimals
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    overrides = list(extra_overrides or [])
    if thresholds and matrix:
        defaults["thresholds"] = {"mode": "absolute", "steps": thresholds}
        defaults["color"] = {"mode": "thresholds"}
        defaults["custom"]["cellOptions"] = {"type": "color-background"}
    elif thresholds:
        overrides.append({"matcher": {"id": "byName", "options": rename.get("Value", "Value")}, "properties": [
            {"id": "thresholds", "value": {"mode": "absolute", "steps": thresholds}},
            {"id": "color", "value": {"mode": "thresholds"}},
            {"id": "custom.cellOptions", "value": {"type": "color-background"}}]})
    if no_value:
        defaults["noValue"] = no_value
    if "Version" in rename.values() and not any(o["matcher"]["options"] == "Version" for o in overrides):
        # a version label such as "5.0" is read as a number: keep one decimal so it is not shown as 5
        overrides.append({"matcher": {"id": "byName", "options": "Version"}, "properties": [{"id": "decimals", "value": 1}]})
    sort_name = rename.get(sort_by, sort_by)
    opts = {"showHeader": True, "cellHeight": "sm", "footer": {"show": False}}
    if sort_name and not matrix:
        opts["sortBy"] = [{"displayName": sort_name, "desc": True}]
    return {"type": "table", "title": title, "description": desc,
            "targets": [tgt(expr, instant=True, fmt="table")],
            "fieldConfig": {"defaults": defaults, "overrides": overrides},
            "options": opts, "transformations": transforms}


def bargauge(title, expr, legend, unit="short", desc="", minv=None, maxv=None, thresholds=None, decimals=None):
    defaults = {"unit": unit, "color": {"mode": "thresholds"},
                "thresholds": {"mode": "absolute", "steps": thresholds or [{"color": "blue", "value": None}]}}
    if minv is not None:
        defaults["min"] = minv
    if maxv is not None:
        defaults["max"] = maxv
    if decimals is not None:
        defaults["decimals"] = decimals
    return {"type": "bargauge", "title": title, "description": desc, "targets": [tgt(expr, legend, instant=True)],
            "fieldConfig": {"defaults": defaults, "overrides": []},
            "options": {"displayMode": "basic", "orientation": "horizontal", "showUnfilled": True,
                        "reduceOptions": {"calcs": ["lastNotNull"], "values": False}}}


def heatmap(title, expr, desc=""):
    return {"type": "heatmap", "title": title, "description": desc,
            "targets": [{"refId": "A", "expr": expr, "format": "heatmap", "legendFormat": "{{le}}", "range": True}],
            "fieldConfig": {"defaults": {"custom": {"scaleDistribution": {"type": "linear"}}}, "overrides": []},
            "options": {"calculate": False, "cellGap": 1, "color": {"scheme": "Oranges", "mode": "scheme", "fill": "dark-orange"},
                        "yAxis": {"unit": "s", "axisPlacement": "left"}, "rowsFrame": {"layout": "auto"},
                        "legend": {"show": True}, "tooltip": {"mode": "single", "yHistogram": True, "show": True}}}


def result_colors():
    mapping = {"success": "green", "unstable": "orange", "failure": "red", "aborted": "gray", "not_built": "gray"}
    return [{"matcher": {"id": "byName", "options": k}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": v}}]}
            for k, v in mapping.items()]


def result_cell_override(field="Result"):
    return [{"matcher": {"id": "byName", "options": field}, "properties": [
        {"id": "custom.cellOptions", "value": {"type": "color-background"}},
        {"id": "mappings", "value": [{"type": "value", "options": {
            "success": {"color": "green", "index": 0}, "unstable": {"color": "orange", "index": 1},
            "failure": {"color": "red", "index": 2}, "aborted": {"color": "gray", "index": 3}}}]}]}]


# Numeric status of the last build of a job, so it can be drawn as coloured
# tiles and as a timeline without a plugin.
STATUS = [("success", 0, "OK", "green"), ("unstable", 1, "Tests failed", "orange"), ("failure", 2, "Broken", "red"), ("aborted", 3, "Aborted", "gray")]


def status_expr(selector):
    """selector: a vector selector of testops_last_build_info (without the result label)."""
    parts = []
    for res, n, _t, _c in STATUS:
        sel = selector.replace("}", ',result="%s"}' % res) if "{" in selector else selector + '{result="%s"}' % res
        parts.append("(max by (jenkins_job)(%s) * %d)" % (sel, n))
    return " or ".join(parts)


def status_mappings():
    return [{"type": "value", "options": {str(n): {"text": t, "color": c, "index": i} for i, (_r, n, t, c) in enumerate(STATUS)}}]


def status_tiles(title, selector, desc=""):
    return {"type": "stat", "title": title, "description": desc,
            "targets": [tgt(status_expr(selector), "{{jenkins_job}}", instant=True)],
            "fieldConfig": {"defaults": {"mappings": status_mappings(), "color": {"mode": "thresholds"},
                                         "thresholds": {"mode": "absolute", "steps": [{"color": "gray", "value": None}]}}, "overrides": []},
            "options": {"colorMode": "background", "graphMode": "none", "textMode": "value_and_name", "justifyMode": "center",
                        "orientation": "auto", "reduceOptions": {"calcs": ["lastNotNull"], "values": False}}}


def status_timeline(title, selector, desc=""):
    return {"type": "state-timeline", "title": title, "description": desc,
            "targets": [tgt(status_expr(selector), "{{jenkins_job}}")],
            "fieldConfig": {"defaults": {"mappings": status_mappings(), "color": {"mode": "thresholds"},
                                         "thresholds": {"mode": "absolute", "steps": [{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 2}, {"color": "gray", "value": 3}]},
                                         "custom": {"fillOpacity": 85, "lineWidth": 0}}, "overrides": []},
            "options": {"mergeValues": True, "showValue": "never", "rowHeight": 0.85, "alignValue": "left",
                        "legend": {"showLegend": False}, "tooltip": {"mode": "single"}}}


def donut(title, expr, desc=""):
    return {"type": "piechart", "title": title, "description": desc, "targets": [tgt(expr, "{{result}}", instant=True)],
            "fieldConfig": {"defaults": {"unit": "short", "decimals": 0, "color": {"mode": "palette-classic"}}, "overrides": result_colors()},
            "options": {"pieType": "donut", "displayLabels": ["percent"], "legend": {"displayMode": "table", "placement": "right", "values": ["value"]},
                        "reduceOptions": {"calcs": ["lastNotNull"], "values": False}, "tooltip": {"mode": "single"}}}


def width_override(field, width):
    return {"matcher": {"id": "byName", "options": field}, "properties": [{"id": "custom.width", "value": width}]}


def merged_table(title, targets, rename, order, hide, unit_by_field=None, desc="", sort_by=None, extra_overrides=None, minv=None, maxv=None):
    """A table whose columns come from several instant queries joined on their shared labels."""
    p = table(title, targets[0][1], desc=desc, extra_overrides=extra_overrides)
    p["targets"] = [tgt(expr, instant=True, fmt="table", ref=ref) for ref, expr in targets]
    exclude = {"Time": True, "__name__": True}
    exclude.update({h: True for h in hide})
    p["transformations"] = [
        {"id": "merge", "options": {}},
        {"id": "convertFieldType", "options": {"conversions": [{"targetField": "build", "destinationType": "number"}]}} if any("build" in e for _, e in targets) else None,
        {"id": "organize", "options": {"excludeByName": exclude, "renameByName": rename, "indexByName": {n: i for i, n in enumerate(order)}}},
    ]
    p["transformations"] = [t for t in p["transformations"] if t]
    for field, unit in (unit_by_field or {}).items():
        p["fieldConfig"]["overrides"].append({"matcher": {"id": "byName", "options": field}, "properties": [{"id": "unit", "value": unit}]})
    if sort_by:
        p["options"]["sortBy"] = [{"displayName": sort_by, "desc": True}]
    return p


VERDICT_COLORS = {"flaky": "orange", "regression": "red", "environmental": "dark-red", "fixed": "green", "ambiguous": "blue"}


def verdict_cell_override(field="Verdict"):
    return [{"matcher": {"id": "byName", "options": field}, "properties": [
        {"id": "custom.cellOptions", "value": {"type": "color-background"}},
        {"id": "mappings", "value": [{"type": "value", "options": {
            k: {"color": v, "index": i} for i, (k, v) in enumerate(VERDICT_COLORS.items())}}]}]}]


def verdict_series_colors():
    return [{"matcher": {"id": "byName", "options": k}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": v}}]}
            for k, v in VERDICT_COLORS.items()]


# -------------------------------------------------------------- expressions
PASSED = lambda w: "sum(increase(%s[%s]))" % (m("testops_tests_total", 'status="passed"'), w)
RAN = lambda w: "sum(increase(%s[%s]))" % (m("testops_tests_total", 'status=~"passed|failed"'), w)


def ratio_by(by, w, num_extra='status="passed"', den_extra='status=~"passed|failed"'):
    g = (" by (%s)" % by) if by else ""
    # builds that do not carry the label (an upstream trigger, a job without the parameter) would form a nameless group
    nz = "".join(',%s!=""' % l.strip() for l in (by or "").split(",") if l.strip() not in ("", "jenkins_job"))
    return "sum%s(increase(%s[%s])) / sum%s(increase(%s[%s]))" % (
        g, m("testops_tests_total", num_extra + nz), w, g, m("testops_tests_total", den_extra + nz), w)


def avg_hist(metric, by, w, extra=""):
    return "sum by (%s)(increase(%s[%s])) / sum by (%s)(increase(%s[%s]))" % (
        by, m(metric + "_sum", extra), w, by, m(metric + "_count", extra), w)


def quant(q, metric, by, w, extra=""):
    return "histogram_quantile(%s, sum by (le%s)(increase(%s[%s])))" % (
        q, ("," + by) if by else "", m(metric + "_bucket", extra), w)


# ---------------------------------------------------------------- profiles
# A "profile" tunes one kind of test: how strict the thresholds are, which
# section comes first and what the dashboard is for. Any type that has no
# profile gets DEFAULT. Add yours here or just generate with --types.
DEFAULT = {"title": None, "blurb": "", "order": ["summary", "recovery", "tests", "stages", "versions"],
           "ok": 0.95, "warn": 0.8, "feedback_slo": 1800, "browser": False}
PROFILES = {
    "unit": {
        "title": "Unit tests",
        "blurb": "Fast feedback: unit suites should be green and quick. Watch the pass rate, the slowest tests and the feedback time.",
        "ok": 0.99, "warn": 0.95, "feedback_slo": 600,
        "order": ["summary", "recovery", "tests", "stages", "versions"],
    },
    "integration": {
        "title": "Integration tests",
        "blurb": "Services, databases and contracts between components. Stage timings matter here: environment start-up often dominates.",
        "ok": 0.97, "warn": 0.9, "feedback_slo": 1800,
        "order": ["summary", "recovery", "stages", "tests", "versions"],
    },
    "e2e": {
        "title": "End-to-end tests",
        "blurb": "Slow and prone to flakiness: start with the flaky tests, then see which version and environment hurt most.",
        "ok": 0.95, "warn": 0.85, "feedback_slo": 3600, "browser": True,
        "order": ["summary", "recovery", "tests", "versions", "stages"],
    },
}


def profile(t):
    p = dict(DEFAULT)
    p.update(PROFILES.get(t, {}))
    if not p["title"]:
        p["title"] = "%s tests" % t.replace("-", " ").replace("_", " ").title()
    if not p["blurb"]:
        p["blurb"] = "Everything about the '%s' test type: health, flaky and slow tests, pipeline stages, versions and environments." % t
    return p


def rag(p):
    return [{"color": "red", "value": None}, {"color": "orange", "value": p["warn"]}, {"color": "green", "value": p["ok"]}]


# ----------------------------------------------------------------- sections
def sec_summary(b, p):
    R = rag(p)
    b.row("Health of the period")
    b.line(4, [
        (4, stat("Test pass rate", PASSED("$__range") + " / " + RAN("$__range"), "percentunit", "Passed / (passed + failed). Skipped tests are ignored.", R, 1, "n/a")),
        (4, stat("Builds", "sum(increase(%s[$__range]))" % m("testops_builds_total"), "short", "Completed builds in the period.", decimals=0)),
        (4, stat("Green builds", "sum(increase(%s[$__range])) / sum(increase(%s[$__range]))" % (m("testops_builds_total", 'result="success"'), m("testops_builds_total")),
                 "percentunit", "Builds that finished SUCCESS. UNSTABLE (tests failed) does not count as green.", R, 1, "n/a")),
        (4, stat("Failed tests", "sum(increase(%s[$__range]))" % m("testops_tests_total", 'status="failed"'), "short", "Failed test executions in the period.", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 50}])),
        (4, stat("Build duration p50", quant(0.5, "testops_build_duration_seconds", "", "$__range"), "s", "Median build duration.", no_value="n/a")),
        (4, stat("Build duration p95", quant(0.95, "testops_build_duration_seconds", "", "$__range"), "s",
                 "95%% of builds finish faster than this. Feedback-time target for this type: %d min." % (p["feedback_slo"] // 60),
                 [{"color": "green", "value": None}, {"color": "orange", "value": p["feedback_slo"]}, {"color": "red", "value": p["feedback_slo"] * 1.5}], no_value="n/a")),
    ])
    b.line(8, [
        (12, ts("Test pass rate by job", [tgt(ratio_by("jenkins_job", "$__rate_interval"), "{{jenkins_job}}")], "percentunit",
                "Passed / (passed + failed) per job.", minv=0, maxv=1)),
        (12, ts("Builds by result", [tgt("sum by (result)(increase(%s[$__rate_interval]))" % m("testops_builds_total"), "{{result}}")], "short",
                "UNSTABLE means the build ran but some tests failed.", bars=True, stack=True, overrides=result_colors())),
    ])
    b.line(8, [
        (8, donut("Result mix of the period", "sum by (result)(increase(%s[$__range]))" % m("testops_builds_total"),
                  "How the builds of the period ended. UNSTABLE means the build ran and some tests failed.")),
        (16, status_timeline("Result of the last build, over time", m("testops_last_build_info").replace("}", "}"),
                             "One lane per job: green when its latest build was OK, orange when tests failed, red when the build broke.")),
    ])
    b.line(8, [
        (12, ts("Tests executed by status", [tgt("sum by (status)(increase(%s[$__rate_interval]))" % m("testops_tests_total"), "{{status}}")], "short",
                bars=True, stack=True, overrides=[{"matcher": {"id": "byName", "options": k}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": v}}]}
                                                  for k, v in {"passed": "green", "failed": "red", "skipped": "gray"}.items()])),
        (12, ts("Build duration p50 / p95", [
            tgt(quant(0.5, "testops_build_duration_seconds", "jenkins_job", "$__rate_interval"), "p50 {{jenkins_job}}"),
            tgt(quant(0.95, "testops_build_duration_seconds", "jenkins_job", "$__rate_interval"), "p95 {{jenkins_job}}", "B")], "s")),
    ])
    b.line(9, [
        (16, table("Last completed builds", m("testops_last_build_info"),
                   rename={"jenkins_job": "Job", "build": "Build", "result": "Result", "version": "Version", "environment": "Environment", "revision": "Revision"},
                   hide=["Value", "instance", "job", "type"], sort_by="Job", extra_overrides=result_cell_override(),
                   order=["jenkins_job", "build", "result", "version", "environment", "project", "revision"],
                   desc="One row per job: the most recent completed build.")),
        (8, bargauge("Failed tests in the last build", "sum by (jenkins_job)(%s)" % m("testops_last_build_tests", 'status="failed"'), "{{jenkins_job}}",
                     "short", thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 10}])),
    ])
    sel = "jenkins_job, build"
    b.line(11, [
        (24, merged_table("Recent builds", [
            ("A", "max by (%s, result)(%s)" % (sel, m("testops_recent_build_info"))),
            ("B", "sum by (%s)(%s)" % (sel, m("testops_recent_build_tests", 'status="failed"'))),
            ("C", "sum by (%s)(%s)" % (sel, m("testops_recent_build_tests", 'status="passed"'))),
            ("D", "max by (%s)(%s)" % (sel, m("testops_recent_build_duration_seconds"))),
            ("E", "max by (%s)(%s) * 1000" % (sel, m("testops_recent_build_timestamp_seconds"))),
        ], rename={"jenkins_job": "Job", "build": "Build", "result": "Result", "Value #B": "Failed", "Value #C": "Passed", "Value #D": "Duration", "Value #E": "Started"},
            order=["jenkins_job", "build", "result", "Value #B", "Value #C", "Value #D", "Value #E"], hide=["Value #A", "instance", "job", "type"],
            unit_by_field={"Duration": "s", "Started": "dateTimeFromNow", "Failed": "short", "Passed": "short"},
            sort_by="Started", extra_overrides=result_cell_override(),
            desc="The latest builds of every selected job, newest first (exporter option collector.recent_builds, default 20). "
                 "Builds without a test report have no Failed / Passed. Pick one job in the variable above for a single list.")),
    ])
    b.line(7, [
        (12, bargauge("Hours since the last build", "(time() - %s) / 3600" % m("testops_last_build_timestamp_seconds"), "{{jenkins_job}}", "h",
                      "Stale pipelines show up here: nobody noticed they stopped running.",
                      thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 24}, {"color": "red", "value": 72}])),
        (12, ts("Builds currently running", [tgt("sum by (jenkins_job)(%s)" % m("testops_builds_running"), "{{jenkins_job}}")], "short", stack=True)),
    ])


def sec_recovery(b, p):
    b.row("Recovery: how fast do we get green again?")
    ttg = lambda q, w: quant(q, "testops_time_to_green_seconds", "", w)
    b.line(4, [
        (6, stat("Median time to green", ttg(0.5, "$__range"), "s",
                 "From the first red build of a streak to the build that turned the job green again.",
                 [{"color": "green", "value": None}, {"color": "orange", "value": p["feedback_slo"] * 4}, {"color": "red", "value": p["feedback_slo"] * 16}], no_value="n/a")),
        (6, stat("p90 time to green", ttg(0.9, "$__range"), "s", "9 out of 10 red streaks were fixed faster than this.", no_value="n/a")),
        (6, stat("Median red builds before green", quant(0.5, "testops_failed_builds_before_green", "", "$__range"), "short",
                 "1 means the first retry or fix already worked.", decimals=1, no_value="n/a")),
        (6, stat("Green again without a code change", "sum(increase(%s[$__range])) / sum(increase(%s[$__range]))" % (m("testops_green_on_rerun_total"), m("testops_time_to_green_seconds_count")),
                 "percentunit", "Share of recoveries where the same revision turned green on a rerun: the red was the environment or a flaky test, not the code.",
                 [{"color": "green", "value": None}, {"color": "orange", "value": 0.3}, {"color": "red", "value": 0.6}], 0, "n/a")),
    ])
    b.line(8, [
        (12, ts("Time to green p50 / p90", [tgt(quant(0.5, "testops_time_to_green_seconds", "", "$__rate_interval"), "p50", "A"),
                                             tgt(quant(0.9, "testops_time_to_green_seconds", "", "$__rate_interval"), "p90", "B")], "s")),
        (12, table("Jobs that are red now", "time() - max by (jenkins_job)(testops_job_red_since_timestamp_seconds{jenkins_job=~\"$jenkins_job\",type=~\"$type\"})",
                   {"jenkins_job": "Job", "Value": "Red for"}, "s", "Jobs whose latest builds have not been green since the time shown.",
                   hide=["Time"], decimals=0, no_value="Every job is green")),
    ])


def sec_tests(b, p):
    flaky = "sum by (jenkins_job, class, test)(increase(%s[$__range]))" % m("testops_test_flaky_transitions_total")
    failed = "sum by (jenkins_job, class, test)(increase(%s[$__range]))" % m("testops_test_failures_total")
    names = {"jenkins_job": "Job", "class": "Class / suite", "test": "Test"}
    order = ["jenkins_job", "class", "test", "Value"]
    b.row("Flaky, failing and slow tests")
    b.line(8, [
        (12, bargauge("Why do tests fail?", "sum by (cause)(increase(%s[$__range]))" % m("testops_test_failure_causes_total"), "{{cause}}", "short",
                      "Failed executions grouped by the cause found in the error message. Timeouts and connection problems point at the environment; assertions and missing elements at the product or the test. Rules: tests.failure_causes.", minv=0, decimals=0)),
        (12, ts("Failure causes over time", [tgt("sum by (cause)(increase(%s[$__rate_interval]))" % m("testops_test_failure_causes_total"), "{{cause}}")], "short",
                bars=True, stack=True)),
    ])
    b.line(4, [
        (6, stat("Tests that failed", "count(%s > 0)" % failed, "short", "Distinct tests with at least one failure in the period.", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 10}])),
        (6, stat("Flaky tests", "count(%s > 0)" % flaky, "short",
                 "Tests that flipped between pass and fail on the same code revision.", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 5}])),
        (6, stat("Skipped tests", "sum(increase(%s[$__range]))" % m("testops_tests_total", 'status="skipped"'), "short", "Skipped test executions.", decimals=0)),
        (6, stat("Test executions", "sum(increase(%s[$__range]))" % m("testops_tests_total"), "short", decimals=0)),
    ])
    by_pattern = bargauge("Tests by verdict", "count by (pattern)(%s)" % m("testops_test_classification"), "{{pattern}}", "short",
                          "How many failing tests fall in each verdict. flaky: different results for the same code. regression: broken now, in a row. "
                          "fixed: healthy again. environmental: fails every time (dead test or broken environment). ambiguous: the rules cannot tell yet.")
    by_pattern["fieldConfig"]["overrides"] = verdict_series_colors()
    b.line(11, [
        (6, by_pattern),
        (18, merged_table("What is wrong with each test?", [
            ("A", "max by (jenkins_job, class, test, pattern, reason)(%s)" % m("testops_test_classification")),
            ("B", "max by (jenkins_job, class, test)(%s)" % m("testops_test_flakiness_score")),
            ("C", "max by (jenkins_job, class, test)(%s)" % m("testops_test_failing_builds")),
        ], rename={"jenkins_job": "Job", "class": "Class / suite", "test": "Test", "pattern": "Verdict", "reason": "Why", "Value #B": "Flakiness score", "Value #C": "Failing builds"},
            order=["jenkins_job", "class", "test", "pattern", "reason", "Value #B", "Value #C"], hide=["Value #A", "instance", "job", "type"],
            unit_by_field={"Flakiness score": "none", "Failing builds": "short"}, sort_by="Flakiness score",
            extra_overrides=verdict_cell_override() + [width_override(n, w) for n, w in {"Job": 160, "Class / suite": 230, "Test": 170, "Verdict": 105, "Why": 160, "Flakiness score": 150, "Failing builds": 110}.items()],
            desc="The exporter classifies every test that has failed from its recent builds (docs/classification.md). "
                 "Flakiness score: 0 = not flaky, 1 = flaky. Failing builds: builds in a row up to the latest one (0 = passing now). "
                 "The full explanation is served by /api/v1/tests.")),
    ])
    b.line(10, [
        (14, table("Top 20 flaky tests", "topk(20, %s > 0)" % flaky, dict(names, Value="Flips"), "short", hide=["instance", "job", "type"], order=order, decimals=0,
                   desc="Counts pass/fail flips between consecutive builds of the same revision (re-runs). Same code, different outcome = flaky.")),
        (10, ts("Flaky flips over time", [tgt("topk(10, sum by (class, test)(increase(%s[$__rate_interval])) > 0)" % m("testops_test_flaky_transitions_total"), "{{class}}.{{test}}")],
                "short", bars=True, stack=True)),
    ])
    b.line(10, [
        (14, table("Top 20 failed tests", "topk(20, %s > 0)" % failed, dict(names, Value="Failures"), "short", hide=["instance", "job", "type"], order=order, decimals=0)),
        (10, ts("Failures over time (top 10 tests)", [tgt("topk(10, sum by (class, test)(increase(%s[$__rate_interval])) > 0)" % m("testops_test_failures_total"), "{{class}}.{{test}}")],
                "short", bars=True, stack=True)),
    ])
    ratio = ("sum by (jenkins_job, class, test)(increase(%s[$__range])) / sum by (jenkins_job, class, test)(increase(%s[$__range]))"
             % (m("testops_test_failures_total"), m("testops_test_runs_total")))
    b.line(9, [
        (14, table("Top 20 by failure ratio", "topk(20, %s > 0)" % ratio, dict(names, Value="Failure ratio"), "percentunit", hide=["instance", "job", "type"], order=order,
                   desc="Failures / executions. Executions are counted since the test failed for the first time, so a brand-new failure starts at 100%.",
                   minv=0, maxv=1, thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 0.1}, {"color": "red", "value": 0.5}])),
        (10, bargauge("Tests in the last builds", "sum by (status)(%s)" % m("testops_last_build_tests"), "{{status}}", "short")),
    ])
    b.line(10, [
        (24, table("Top 20 slowest tests (last build of each job)", "topk(20, %s)" % m("testops_test_duration_seconds"),
                   dict(names, Value="Duration", version="Version", environment="Environment", browser="Browser"), "s",
                   hide=["instance", "job", "type", "project"], order=order + ["version", "environment", "browser"],
                   thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 30}, {"color": "red", "value": 120}],
                   desc="Exporter option tests.top_slowest controls how many tests per job are exported.")),
    ])


def sec_stages(b, p):
    S = 'stage=~"$stage"'
    b.row("Pipeline stages: where does the time go?")
    b.line(9, [
        (12, ts("Average stage duration", [tgt(avg_hist("testops_stage_duration_seconds", "stage", "$__rate_interval", S), "{{stage}}")], "s",
                "Stacked: the total height is the time of a typical pipeline run.", stack=True)),
        (12, ts("Stage duration p95", [tgt(quant(0.95, "testops_stage_duration_seconds", "stage", "$__rate_interval", S), "{{stage}}")], "s",
                "Slow outliers: 95% of executions of the stage finish faster than this.")),
    ])
    b.line(9, [
        (10, bargauge("Stage breakdown of the last build", "sum by (stage)(%s)" % m("testops_last_stage_duration_seconds", S), "{{stage}}", "s",
                      "Adds up the jobs selected in the variable above. Pick one job for a precise breakdown.")),
        (14, table("Slowest stages (average)", "topk(15, %s)" % avg_hist("testops_stage_duration_seconds", "jenkins_job, stage", "$__range", S),
                   {"jenkins_job": "Job", "stage": "Stage", "Value": "Average"}, "s", hide=["instance", "job"], order=["jenkins_job", "stage", "Value"])),
    ])
    b.line(9, [
        (12, table("Stage failure rate", "topk(15, sum by (jenkins_job, stage)(increase(%s[$__range])) / sum by (jenkins_job, stage)(increase(%s[$__range])) > 0)"
                   % (m("testops_stage_runs_total", S + ',result="failure"'), m("testops_stage_runs_total", S)),
                   {"jenkins_job": "Job", "stage": "Stage", "Value": "Failure rate"}, "percentunit", hide=["instance", "job"], minv=0, maxv=1,
                   order=["jenkins_job", "stage", "Value"],
                   thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 0.05}, {"color": "red", "value": 0.2}],
                   no_value="No stage has failed in this period")),
        (12, ts("Stage executions by result", [tgt("sum by (result)(increase(%s[$__rate_interval]))" % m("testops_stage_runs_total", S), "{{result}}")], "short",
                bars=True, stack=True, overrides=result_colors())),
    ])
    b.line(9, [
        (24, heatmap("Build duration distribution", "sum by (le)(increase(%s[$__rate_interval]))" % m("testops_build_duration_seconds_bucket"),
                     "How long builds take. A second band appearing means a new slow path (retries, bigger environment...).")),
    ])


def sec_versions(b, p):
    R = rag(p)
    b.row("Versions and environments: where does it fail?")
    panels = [
        (8, bargauge("Pass rate by version", ratio_by("version", "$__range"), "{{version}}", "percentunit", minv=0, maxv=1, thresholds=R)),
        (8, bargauge("Pass rate by environment", ratio_by("environment", "$__range"), "{{environment}}", "percentunit", minv=0, maxv=1, thresholds=R)),
    ]
    if p["browser"]:
        panels.append((8, bargauge("Pass rate by browser", ratio_by("browser", "$__range"), "{{browser}}", "percentunit",
                                   "Needs a `browser` label: map your browser build parameter in rules[].parameters.", minv=0, maxv=1, thresholds=R)))
    else:
        panels.append((8, bargauge("Pass rate by job", ratio_by("jenkins_job", "$__range"), "{{jenkins_job}}", "percentunit", minv=0, maxv=1, thresholds=R)))
    b.line(8, panels)
    b.line(9, [
        (12, table("Pass rate: version x environment", ratio_by("version, environment", "$__range"),
                   rename={}, unit="percentunit", hide=[],
                   matrix={"columnField": "environment", "rowField": "version", "valueField": "Value", "emptyValue": "null"},
                   minv=0, maxv=1, thresholds=R, desc="Every cell is a version tested in an environment. Red cells deserve attention before release.",
                   extra_overrides=[{"matcher": {"id": "byName", "options": "version\\environment"}, "properties": [
                       {"id": "custom.cellOptions", "value": {"type": "auto"}}, {"id": "color", "value": {"mode": "fixed", "fixedColor": "text"}},
                       {"id": "unit", "value": "none"}, {"id": "decimals", "value": 1}]}])),
        (12, ts("Pass rate over time by version", [tgt(ratio_by("version", "$__rate_interval"), "{{version}}")], "percentunit", minv=0, maxv=1)),
    ])
    b.line(8, [
        (12, ts("Failed tests by version", [tgt("sum by (version)(increase(%s[$__rate_interval]))" % m("testops_tests_total", 'status="failed",version!=""'), "{{version}}")], "short", bars=True, stack=True)),
        (12, ts("Failed tests by environment", [tgt("sum by (environment)(increase(%s[$__rate_interval]))" % m("testops_tests_total", 'status="failed",environment!=""'), "{{environment}}")], "short", bars=True, stack=True)),
    ])
    b.line(8, [
        (12, bargauge("Pass rate by agent", ratio_by("agent", "$__range"), "{{agent}}", "percentunit",
                      "A test that fails on one machine only points at that machine, not at the test. Needs `build_labels.agent: agent` in the exporter configuration.",
                      minv=0, maxv=1, thresholds=R)),
        (12, ts("Failed tests by agent", [tgt("sum by (agent)(increase(%s[$__rate_interval]))" % m("testops_tests_total", 'status="failed",agent!=""'), "{{agent}}")], "short",
                "Needs `build_labels.agent: agent`.", bars=True, stack=True)),
    ])
    b.line(8, [
        (12, bargauge("Pass rate by trigger", ratio_by("trigger", "$__range"), "{{trigger}}", "percentunit",
                      "Scheduled (timer), commit (scm), manual (user) or upstream runs. Nightly runs failing more than manual ones usually means a slow drift. Needs `build_labels.cause: trigger`.",
                      minv=0, maxv=1, thresholds=R)),
        (12, ts("Builds by trigger", [tgt("sum by (trigger)(increase(%s[$__rate_interval]))" % m("testops_builds_total", 'trigger!=""'), "{{trigger}}")], "short",
                "Needs `build_labels.cause: trigger`.", bars=True, stack=True)),
    ])
    b.line(10, [
        (14, table("Top failing tests by version",
                   "topk(25, sum by (version, jenkins_job, class, test)(increase(%s[$__range])) > 0)" % m("testops_test_failures_total", 'version!=""'),
                   {"version": "Version", "jenkins_job": "Job", "class": "Class / suite", "test": "Test", "Value": "Failures"}, hide=["instance", "job", "type"],
                   order=["version", "jenkins_job", "class", "test", "Value"], decimals=0,
                   desc="A test failing only on one version points to a regression; failing everywhere points to the test.")),
        (10, table("Builds by version and result", "sum by (version, result)(increase(%s[$__range])) > 0" % m("testops_builds_total", 'version!=""'),
                   {"version": "Version", "result": "Result", "Value": "Builds"}, hide=["instance", "job", "type"], decimals=0, order=["version", "result", "Value"],
                   extra_overrides=result_cell_override("Result"), sort_by="Builds")),
    ])
    b.line(8, [
        (12, ts("Average build duration by environment", [tgt(avg_hist("testops_build_duration_seconds", "environment", "$__rate_interval", 'environment!=""'), "{{environment}}")], "s")),
        (12, ts("Average build duration by version", [tgt(avg_hist("testops_build_duration_seconds", "version", "$__rate_interval", 'version!=""'), "{{version}}")], "s")),
    ])


SECTIONS = {"summary": sec_summary, "recovery": sec_recovery, "tests": sec_tests, "stages": sec_stages, "versions": sec_versions}


# --------------------------------------------------------------- dashboards
def type_dashboard(t):
    p = profile(t)
    b = Board("testops-%s" % t, "TestOps / %s" % p["title"], p["blurb"], type_vars(t))
    b.d["tags"].append(t)
    for name in p["order"]:
        SECTIONS[name](b, p)
    b.save("testops-%s.json" % t)


def home(types):
    """Landing page: one line per test type with four numbers and a link. It
    deliberately has no deep analysis; each type has its own dashboard."""
    b = Board("testops-home", "TestOps / Home",
              "Start here: the state of each type of test at a glance. Click a card to open the full dashboard of that type.", [var_ds()])
    links = "  ·  ".join("[%s](/d/testops-%s)" % (profile(t)["title"], t) for t in types)
    b.line(3, [(24, {"type": "text", "title": "Each type of test has its own dashboard",
                     "options": {"mode": "markdown", "content": links}})])
    for t in types:
        p = profile(t)
        T = 'type="%s"' % t
        link = [{"title": "Open %s dashboard" % p["title"], "url": "/d/testops-%s?${__url_time_range}" % t, "targetBlank": False}]
        b.row(p["title"])
        cards = [
            stat("Pass rate", "sum(increase(testops_tests_total{%s,status=\"passed\"}[$__range])) / sum(increase(testops_tests_total{%s,status=~\"passed|failed\"}[$__range]))" % (T, T),
                 "percentunit", "", rag(p), 1, "n/a"),
            stat("Green builds", "sum(increase(testops_builds_total{%s,result=\"success\"}[$__range])) / sum(increase(testops_builds_total{%s}[$__range]))" % (T, T),
                 "percentunit", "", rag(p), 1, "n/a"),
            stat("Flaky tests", "count(sum by (jenkins_job, class, test)(increase(testops_test_flaky_transitions_total{%s}[$__range])) > 0)" % T, "short", "", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 5}]),
            stat("Build duration p95", "histogram_quantile(0.95, sum by (le)(increase(testops_build_duration_seconds_bucket{%s}[$__range])))" % T, "s", "",
                 [{"color": "green", "value": None}, {"color": "orange", "value": p["feedback_slo"]}, {"color": "red", "value": p["feedback_slo"] * 1.5}], no_value="n/a"),
        ]
        if t == "contract":   # contract suites usually publish no per-test results: show the builds instead
            cards[0] = stat("Builds", "sum(increase(testops_builds_total{%s}[$__range]))" % T, "short", "Builds of the period.", decimals=0)
        for c in cards:
            c["links"] = link
        b.line(4, [(6, c) for c in cards])
    b.row("Right now: the last build of every job")
    b.line(7, [
        (5, stat("Jenkins reachable", "min(testops_exporter_last_poll_success)", "short",
                 "1 when the last poll of the Jenkins API finished without errors. 0 means the data on these dashboards is getting old.",
                 [{"color": "red", "value": None}, {"color": "green", "value": 1}], 0, "n/a")),
        (19, status_tiles("Status of every job", "testops_last_build_info",
                          "One tile per job, coloured by the result of its latest completed build: OK, tests failed, broken or aborted.")),
    ])
    b.line(8, [
        (24, table("Last completed build of every job", "testops_last_build_info",
                   rename={"jenkins_job": "Job", "build": "Build", "result": "Result", "type": "Type", "version": "Version", "environment": "Environment"},
                   hide=["Value", "instance", "job", "revision", "agent", "trigger", "browser"], sort_by="Job", extra_overrides=result_cell_override() + [
                       {"matcher": {"id": "byName", "options": "Version"}, "properties": [{"id": "decimals", "value": 1}]}],
                   order=["jenkins_job", "type", "build", "result", "version", "environment"],
                   desc="One row per job: the most recent completed build. Red rows are the ones to look at.")),
    ])
    b.row("Jenkins capacity: do tests wait for a machine?")
    b.line(4, [
        (6, stat("Builds waiting for an executor", "sum(testops_jenkins_queue_items{state=~\"waiting|stuck\"})", "short",
                 "Builds in the queue that could start if an executor were free.", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 5}])),
        (6, stat("Longest wait in the queue", "max(testops_jenkins_queue_oldest_wait_seconds)", "s",
                 "Time the oldest build has waited for an executor. Feedback time lost to capacity.",
                 [{"color": "green", "value": None}, {"color": "orange", "value": 300}, {"color": "red", "value": 900}], no_value="0")),
        (6, stat("Busy executors", "sum(testops_jenkins_executors{state=\"busy\"}) / (sum(testops_jenkins_executors{state=~\"busy|idle\"}) > 0)", "percentunit",
                 "Share of the online executors that are running something.", [{"color": "green", "value": None}, {"color": "orange", "value": 0.8}, {"color": "red", "value": 0.95}], 1, "n/a")),
        (6, stat("Offline agents", "max(testops_jenkins_nodes_offline)", "short", "Agents that are offline right now.", decimals=0,
                 thresholds=[{"color": "green", "value": None}, {"color": "orange", "value": 1}, {"color": "red", "value": 3}])),
    ])
    b.line(8, [
        (12, ts("Queue by state", [tgt("sum by (state)(testops_jenkins_queue_items)", "{{state}}")], "short", "waiting: needs an executor. blocked: waits for another build or a lock. stuck: no node can run it.", stack=True)),
        (12, ts("Executors", [tgt("sum by (state)(testops_jenkins_executors)", "{{state}}")], "short", "offline = executors of agents that are down.", stack=True,
                overrides=[{"matcher": {"id": "byName", "options": k}, "properties": [{"id": "color", "value": {"mode": "fixed", "fixedColor": v}}]}
                           for k, v in {"busy": "orange", "idle": "green", "offline": "red"}.items()])),
    ])
    b.save("testops-home.json")


if __name__ == "__main__":
    import argparse
    import glob
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--types", default="unit,integration,e2e,contract",
                    help="comma separated test types; one dashboard is generated for each (must match the 'type' of your rules)")
    types = [x.strip() for x in ap.parse_args().types.split(",") if x.strip()]
    os.makedirs(OUT, exist_ok=True)
    for old in glob.glob(os.path.join(OUT, "testops-*.json")):
        os.remove(old)
    home(types)
    for t in types:
        type_dashboard(t)
