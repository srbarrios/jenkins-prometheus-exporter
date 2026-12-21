#!/usr/bin/env python3
"""Run a realistic, long workload against a real Jenkins (seed.py is not needed).

It creates five Pipeline jobs of three kinds (unit, integration, e2e), a few
inbound agents and then, for --hours, keeps starting builds with generated
JUnit results: flaky tests, regressions that start with a new revision and are
fixed later, a quarantined test that always fails, tests that fail with
timeouts and refused connections, failures that only happen in one environment
or version, reruns of red builds on the same revision, a cron job, an upstream
job, bursts that fill the queue, and an agent that goes offline from time to
time. The point is data for the Grafana dashboards: nothing here is secret or
tied to a company.

  sudo python3 hack/real-jenkins/soak.py http://localhost:8081 --hours 4

It needs `docker` (the agents are containers) and the Jenkins plugins of
hack/real-jenkins/Dockerfile. Run it with sudo or as a user that can use docker.
"""
import argparse
import base64
import collections
import json
import os
import random
import subprocess
import sys
import time
import urllib.parse
from xml.sax.saxutils import escape, quoteattr

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import seed  # noqa: E402

XML = {"Content-Type": "application/xml"}
FORM = {"Content-Type": "application/x-www-form-urlencoded"}
AGENTS = ["agent-1", "agent-2", "agent-3"]
VERSIONS = ["5.0", "5.1"]
ENVIRONMENTS = ["qa", "staging"]
BROWSERS = ["chrome", "firefox"]

MESSAGES = {
    "assertion": "org.opentest4j.AssertionFailedError: expected: <200> but was: <500>",
    "assertion2": "AssertionError: expected 3 items in the cart but was 2",
    "timeout": "java.net.SocketTimeoutException: Read timed out",
    "connection": "java.net.ConnectException: Connection refused (Connection refused)",
    "element": "org.openqa.selenium.NoSuchElementException: no such element: Unable to locate element: #checkout",
    "server": "HTTP status 503 Service Unavailable from payments:8080",
    "oom": "java.lang.OutOfMemoryError: Java heap space",
}

PIPELINE = r'''
pipeline {
  agent any
  stages {
    stage('Checkout') { steps { sleep params.CHECKOUT.toInteger() } }
    stage('Build') { steps { sleep params.BUILD.toInteger() } }
    stage('Provision environment') {
      when { expression { params.PROVISION.toInteger() > 0 } }
      steps { sleep params.PROVISION.toInteger() }
    }
    stage('Tests') {
      steps {
        writeFile file: 'results/r.xml', text: params.RESULTS
        junit 'results/*.xml'
        sleep params.TESTS.toInteger()
      }
    }
    stage('Publish') { steps { sleep params.PUBLISH.toInteger() } }
  }
}
'''
CRON_PIPELINE = PIPELINE.replace("agent any", "agent any\n  triggers { cron('H/7 * * * *') }", 1)
UPSTREAM = r'''
pipeline {
  agent any
  stages {
    stage('Integration') { steps { build job: 'integration-api', wait: false, parameters: [string(name: 'REV', value: params.REV)] } }
    stage('E2E smoke') { steps { build job: 'e2e-web-smoke', wait: false, parameters: [string(name: 'REV', value: params.REV)] } }
  }
}
'''
PARAM_NAMES = ["VERSION", "ENVIRONMENT", "BROWSER", "REV", "RESULTS", "NONCE", "CHECKOUT", "BUILD", "PROVISION", "TESTS", "PUBLISH"]
ALL_PASS = '<testsuite name="idle" tests="1"><testcase classname="idle.Heartbeat" name="testAlive" time="0.01"/></testsuite>'


def job_xml(script, params=PARAM_NAMES):
    defaults = {"RESULTS": ALL_PASS, "CHECKOUT": "3", "BUILD": "10", "PROVISION": "0", "TESTS": "10", "PUBLISH": "2", "REV": "c0000", "VERSION": "5.1", "ENVIRONMENT": "qa"}
    pxml = "".join("<hudson.model.StringParameterDefinition><name>%s</name><defaultValue>%s</defaultValue></hudson.model.StringParameterDefinition>"
                   % (n, escape(defaults.get(n, ""))) for n in params)
    return ('<?xml version="1.0"?><flow-definition plugin="workflow-job"><description/><keepDependencies>false</keepDependencies>'
            "<properties><hudson.model.ParametersDefinitionProperty><parameterDefinitions>%s</parameterDefinitions>"
            "</hudson.model.ParametersDefinitionProperty></properties>"
            '<definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition" plugin="workflow-cps">'
            "<script>%s</script><sandbox>true</sandbox></definition><triggers/></flow-definition>" % (pxml, escape(script)))


class Test:
    def __init__(self, cls, name, base, **kw):
        self.cls, self.name, self.base = cls, name, base
        self.flaky = kw.get("flaky", 0.0)        # failure probability per build, any revision
        self.msg = kw.get("msg", "assertion")
        self.env_only = kw.get("env_only")        # fails only in this environment
        self.ver_only = kw.get("ver_only")        # fails only in this version
        self.always = kw.get("always", False)     # quarantined: fails every build
        self.skip = kw.get("skip", 0.0)
        self.broken_until = 0                     # builds left of a regression


class Job:
    def __init__(self, name, kind, weight, rng, areas, per_area, cron=False, provision=0, browsers=False, tests_secs=(10, 30), build_secs=(8, 30)):
        self.name, self.kind, self.weight, self.cron = name, kind, weight, cron
        self.rng, self.provision, self.browsers = rng, provision, browsers
        self.tests_secs, self.build_secs = tests_secs, build_secs
        self.tests = [Test("%s.%s" % (kind, a), "test%s%02d" % (a, i), rng.uniform(0.05, 1.5) * (6 if kind == "e2e" else 1 if kind == "integration" else 0.2))
                      for a in areas for i in range(1, per_area + 1)]
        self.rev, self.since_rev, self.builds, self.regressed = 0, 0, 0, 0

    def new_rev(self):
        self.rev += 1
        self.since_rev = 0
        return "c%04d" % self.rev

    def current_rev(self):
        return "c%04d" % self.rev


def make_jobs(rng):
    unit = Job("unit-core", "unit", 40, rng, ["Cart", "Catalog", "Pricing", "Search", "Users", "Orders", "Tax", "Shipping"], 6, cron=True)
    pay = Job("unit-payments", "unit", 20, rng, ["Card", "Refund", "Invoice", "Ledger"], 6)
    integ = Job("integration-api", "integration", 20, rng, ["OrdersApi", "CatalogApi", "UsersApi", "PaymentsApi", "Db"], 7, provision=45, tests_secs=(50, 110))
    nightly = Job("e2e-web-nightly", "e2e", 8, rng, ["Login", "Checkout", "Search", "Profile", "Wishlist", "Returns"], 6, provision=40, browsers=True, tests_secs=(90, 190), build_secs=(20, 50))
    smoke = Job("e2e-web-smoke", "e2e", 12, rng, ["Smoke", "Home", "Cart"], 4, provision=25, browsers=True, tests_secs=(40, 80), build_secs=(10, 25))
    for j in (unit, pay, integ, nightly, smoke):
        ts = j.tests
        for t in rng.sample(ts, 2):
            t.flaky = rng.uniform(0.02, 0.09)
            t.msg = {"unit": "assertion2", "integration": "timeout", "e2e": "element"}[j.kind]
        t = rng.choice(ts)
        t.flaky, t.msg = 0.14, "timeout"        # infrastructure-prone: becomes environmental
        rng.choice(ts).env_only = "staging"
        rng.choice(ts).ver_only = "5.1"
        for t in rng.sample(ts, 2):
            t.skip = 0.05
    nightly.tests[3].always, nightly.tests[3].msg = True, "connection"
    # slow tests
    for j in (unit, integ, nightly):
        j.tests[0].base *= 14
    return [unit, pay, integ, nightly, smoke]


def results_xml(job, env, ver, rng):
    """JUnit XML for one build, and how many tests failed."""
    by_class = collections.OrderedDict()
    failed = 0
    for t in job.tests:
        fails, msg = False, None
        if t.always:
            fails, msg = True, t.msg
        elif t.broken_until > 0:
            fails, msg = True, "assertion"
        elif t.flaky and rng.random() < t.flaky:
            fails, msg = True, t.msg
        elif t.env_only == env and rng.random() < 0.25:
            fails, msg = True, "connection"
        elif t.ver_only == ver and rng.random() < 0.2:
            fails, msg = True, "assertion"
        dur = max(0.01, rng.lognormvariate(0, 0.35) * t.base)
        case = '<testcase classname=%s name=%s time="%.3f">' % (quoteattr(t.cls), quoteattr(t.name), dur)
        if fails:
            failed += 1
            case += "<failure message=%s>%s</failure>" % (quoteattr(MESSAGES[msg]), escape(MESSAGES[msg] + "\n\tat %s.%s(%s.java:42)" % (t.cls, t.name, t.cls.split(".")[-1])))
        elif t.skip and rng.random() < t.skip:
            case += "<skipped/>"
        case += "</testcase>"
        by_class.setdefault(t.cls, []).append(case)
    suites = "".join('<testsuite name=%s tests="%d">%s</testsuite>' % (quoteattr(c), len(v), "".join(v)) for c, v in by_class.items())
    return "<testsuites>%s</testsuites>" % suites, failed


def start_build(job, params):
    st, _ = seed.req("/job/shop/job/%s/buildWithParameters" % job, urllib.parse.urlencode(params).encode(), FORM)
    return st


def plan_build(job, rng, rev=None):
    job.builds += 1
    job.since_rev += 1
    # a new commit every 3 to 6 builds, so several builds share a revision
    if rev is None and job.since_rev > rng.randint(3, 6):
        rev = job.new_rev()
        # now and then the new commit breaks a test for a few builds (regression)
        if rng.random() < 0.18:
            t = rng.choice(job.tests)
            if not t.always and t.broken_until == 0:
                t.broken_until = rng.randint(3, 8)
    rev = rev or job.current_rev()
    env, ver = rng.choice(ENVIRONMENTS), rng.choice(VERSIONS)
    xml, failed = results_xml(job, env, ver, rng)
    for t in job.tests:
        if t.broken_until > 0 and rng.random() < 0.5:   # fixed by a later commit
            t.broken_until -= 1
    p = {"VERSION": ver, "ENVIRONMENT": env, "REV": rev, "RESULTS": xml, "NONCE": "%x" % rng.getrandbits(40),
         "CHECKOUT": rng.randint(2, 6), "BUILD": rng.randint(*job.build_secs), "PROVISION": job.provision and rng.randint(job.provision // 2, job.provision * 2),
         "TESTS": rng.randint(*job.tests_secs), "PUBLISH": rng.randint(1, 4)}
    if job.browsers:
        p["BROWSER"] = rng.choice(BROWSERS)
    return p, failed


def docker(*a):
    return subprocess.run(["docker", *a], capture_output=True, text=True)


def groovy(script):
    return seed.req("/scriptText", urllib.parse.urlencode({"script": script}).encode(), FORM)[1].decode()


def ensure_agents():
    for name in AGENTS:
        secret = groovy('''import jenkins.model.*; import hudson.slaves.*
def j = Jenkins.get()
if (j.getNode("%s") == null) { def s = new DumbSlave("%s", "/home/jenkins/agent", new JNLPLauncher(true)); s.setNumExecutors(2); j.addNode(s) }
println(j.getComputer("%s").getJnlpMac())''' % (name, name, name)).strip()
        if docker("inspect", "rj-" + name).returncode != 0:
            r = docker("run", "-d", "--name", "rj-" + name, "--network", "host", "jenkins/inbound-agent:latest",
                       "-url", seed.BASE, "-name", name, "-secret", secret, "-webSocket", "-workDir", "/home/jenkins/agent")
            print("agent", name, "started" if r.returncode == 0 else r.stderr)
        else:
            docker("start", "rj-" + name)


def ensure_jobs():
    # the job names are looked up under the folder "shop"
    seed.req("/createItem?name=shop", seed.FOLDER_XML.encode(), XML)
    for name, script in [("unit-core", CRON_PIPELINE), ("unit-payments", PIPELINE), ("integration-api", PIPELINE),
                         ("e2e-web-nightly", PIPELINE), ("e2e-web-smoke", PIPELINE)]:
        x = job_xml(script)
        seed.req("/job/shop/createItem?name=" + name, x.encode(), XML)
        print("job", name, seed.req("/job/shop/job/%s/config.xml" % name, x.encode(), XML)[0])
    x = job_xml(UPSTREAM, ["REV"])
    seed.req("/job/shop/createItem?name=release-train", x.encode(), XML)
    print("job release-train", seed.req("/job/shop/job/release-train/config.xml", x.encode(), XML)[0])


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("base", nargs="?", default="http://localhost:8081")
    ap.add_argument("--hours", type=float, default=4)
    ap.add_argument("--seed", type=int, default=7)
    ap.add_argument("--tick", type=float, default=36, help="average seconds between builds started by the driver")
    a = ap.parse_args()
    seed.BASE = a.base
    rng = random.Random(a.seed)
    print("waiting for Jenkins", flush=True)
    for _ in range(120):
        try:
            seed.req("/api/json")
            break
        except Exception:
            time.sleep(3)
    ensure_agents()
    ensure_jobs()
    jobs = make_jobs(rng)
    end = time.time() + a.hours * 3600
    pending = []                      # reruns of red builds: (when, job, params)
    next_burst = time.time() + rng.uniform(900, 1500)
    next_offline = time.time() + rng.uniform(1800, 2700)
    back_online = None
    n = 0
    print("running until", time.strftime("%H:%M:%S", time.localtime(end)), flush=True)
    while time.time() < end:
        now = time.time()
        # reruns first
        for item in [p for p in pending if p[0] <= now]:
            pending.remove(item)
            _, job, params = item
            params = dict(params, NONCE="%x" % rng.getrandbits(40), RESULTS=results_xml(job, params["ENVIRONMENT"], params["VERSION"], rng)[0])
            start_build(job.name, params)
        if now >= next_burst:
            next_burst = now + rng.uniform(1500, 2700)
            for _ in range(rng.randint(6, 10)):
                j = rng.choice(jobs)
                p, _f = plan_build(j, rng)
                start_build(j.name, p)
            print("burst at", time.strftime("%H:%M"), flush=True)
        if now >= next_offline and back_online is None:
            victim = rng.choice(AGENTS[1:])
            docker("stop", "rj-" + victim)
            back_online = (now + rng.uniform(300, 480), victim)
            next_offline = now + rng.uniform(2400, 3600)
            print(victim, "offline at", time.strftime("%H:%M"), flush=True)
        if back_online and now >= back_online[0]:
            docker("start", "rj-" + back_online[1])
            back_online = None
        # one build of a job picked by weight
        job = rng.choices(jobs, [j.weight for j in jobs])[0]
        params, failed = plan_build(job, rng)
        start_build(job.name, params)
        n += 1
        if failed and rng.random() < 0.5:     # somebody reruns the red build on the same revision
            pending.append((now + rng.uniform(40, 200), job, params))
        if n % 25 == 0:
            seed.req("/job/shop/job/release-train/buildWithParameters", urllib.parse.urlencode({"REV": job.current_rev()}).encode(), FORM)
        if n % 20 == 0:
            print(time.strftime("%H:%M"), "started", n, "builds", flush=True)
        time.sleep(rng.expovariate(1.0 / a.tick))
    if back_online:
        docker("start", "rj-" + back_online[1])
    print("done", n, "builds started", flush=True)


if __name__ == "__main__":
    main()
