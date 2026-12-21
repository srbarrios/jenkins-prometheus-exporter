#!/usr/bin/env python3
"""Seed the signals added in v0.3 against a real Jenkins (run seed.py first).

What it creates, and what the exporter should then show:

  agent-1              a second node (inbound agent, started with docker)  -> agent label: built-in and agent-1
  shop/unit-nightly    cron every minute                                    -> trigger label: timer
  shop/smoke           calls shop/e2e-nightly with `build job:`             -> trigger label: upstream
  shop/e2e-nightly     extra builds started by a user, failing with a
                       timeout and with an assertion message                 -> failure causes: timeout, assertion
  a burst of builds    more than the executors can run                       -> queue items > 0

Usage:
  python3 hack/real-jenkins/seed_signals.py http://localhost:8081 [--agent-docker]
"""
import json
import subprocess
import sys
import time
import urllib.parse
import urllib.request
from xml.sax.saxutils import escape

sys.path.insert(0, __import__("os").path.dirname(__file__))
import seed  # noqa: E402

XML = {"Content-Type": "application/xml"}
TXT = {"Content-Type": "application/x-www-form-urlencoded"}

UNIT = r'''
pipeline {
  agent any
  triggers { cron('* * * * *') }
  stages {
    stage('Unit tests') {
      steps {
        sleep 2
        writeFile file: 'results/u.xml', text: '<testsuite name="unit.Cart" tests="2"><testcase classname="unit.Cart" name="testAdd" time="0.2"/><testcase classname="unit.Cart" name="testRemove" time="0.1"/></testsuite>'
        junit 'results/*.xml'
      }
    }
  }
}
'''
SMOKE = r'''
pipeline {
  agent any
  stages { stage('Trigger e2e') { steps { build job: 'e2e-nightly', parameters: [string(name: 'FAILING', value: ''), string(name: 'REV', value: 'r3')], wait: false } } }
}
'''
SLOW_E2E = r'''
pipeline {
  agent any
  stages {
    stage('Prepare') { steps { sleep 1 } }
    stage('E2E tests') {
      steps {
        script {
          def failing = params.FAILING.split(',') as List
          def cases = ['testLogin','testCheckout','testSearch'].collect { n ->
            failing.contains(n)
              ? "<testcase classname=\"e2e.Shop\" name=\"${n}\" time=\"2.5\"><failure message=\"${params.MESSAGE}\">trace</failure></testcase>"
              : "<testcase classname=\"e2e.Shop\" name=\"${n}\" time=\"0.5\"/>" }.join('')
          writeFile file: 'results/r.xml', text: "<testsuite name=\"e2e.Shop\" tests=\"3\">${cases}</testsuite>"
        }
        junit 'results/*.xml'
        sleep params.SLEEP.toInteger()
      }
    }
  }
}
'''


def job_xml(script, params=()):
    pxml = "".join("<hudson.model.StringParameterDefinition><name>%s</name><defaultValue>%s</defaultValue></hudson.model.StringParameterDefinition>" % p for p in params)
    props = ("<properties><hudson.model.ParametersDefinitionProperty><parameterDefinitions>%s</parameterDefinitions>"
             "</hudson.model.ParametersDefinitionProperty></properties>" % pxml) if params else "<properties/>"
    return ('<?xml version="1.0"?><flow-definition plugin="workflow-job"><description/><keepDependencies>false</keepDependencies>'
            + props + '<definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition" plugin="workflow-cps">'
            "<script>%s</script><sandbox>true</sandbox></definition><triggers/></flow-definition>" % escape(script))


def upsert(name, xml):
    seed.req("/job/shop/createItem?name=" + name, xml.encode(), XML)
    print("job", name, seed.req("/job/shop/job/%s/config.xml" % name, xml.encode(), XML)[0])


def groovy(script):
    return seed.req("/scriptText", urllib.parse.urlencode({"script": script}).encode(), TXT)[1].decode()


def add_agent(use_docker):
    out = groovy('''
import jenkins.model.*; import hudson.slaves.*
def j = Jenkins.get()
if (j.getNode("agent-1") == null) {
  j.addNode(new DumbSlave("agent-1", "/home/jenkins/agent", new JNLPLauncher(true)))
}
println(j.getComputer("agent-1").getJnlpMac())''').strip()
    print("agent-1 secret ready")
    if use_docker:
        subprocess.run(["docker", "rm", "-f", "rj-agent"], capture_output=True)
        subprocess.run(["docker", "run", "-d", "--name", "rj-agent", "--network", "host", "jenkins/inbound-agent:latest",
                        "-url", seed.BASE, "-name", "agent-1", "-secret", out, "-webSocket", "-workDir", "/home/jenkins/agent"], check=True)
    for _ in range(60):
        st, body = seed.req("/computer/agent-1/api/json?tree=offline")
        if st == 200 and not json.loads(body)["offline"]:
            print("agent-1 online")
            return
        time.sleep(2)
    print("WARNING: agent-1 did not come online")


def run(job, **params):
    st, _ = seed.req("/job/shop/job/%s/buildWithParameters?%s" % (job, urllib.parse.urlencode(params)), b"", method="POST")
    return st


def main():
    use_docker = "--agent-docker" in sys.argv
    sys.argv = [a for a in sys.argv if a != "--agent-docker"]
    add_agent(use_docker)
    params = [("VERSION", "1.0"), ("ENVIRONMENT", "qa"), ("REV", "r1"), ("FAILING", ""), ("MESSAGE", "boom"), ("SLEEP", "0")]
    upsert("e2e-nightly", job_xml(SLOW_E2E, params))
    upsert("unit-nightly", job_xml(UNIT))
    upsert("smoke", job_xml(SMOKE))
    # failures with different messages, started by a person (anonymous here)
    msgs = ["java.net.SocketTimeoutException: Read timed out", "java.net.SocketTimeoutException: Read timed out",
            "Connection refused (Connection refused)", "AssertionError: expected 5 but was 6", "java.net.SocketTimeoutException: Read timed out"]
    for m in msgs:
        run("e2e-nightly", FAILING="testCheckout", MESSAGE=m, REV="r4", SLEEP="0")
        time.sleep(1)
    run("smoke")  # upstream cause
    # a burst, longer than the executors can take: the queue fills up
    for i in range(10):
        run("e2e-nightly", FAILING="", REV="r5", SLEEP="25")
    print("burst sent; queue now:", seed.req("/queue/api/json?tree=items[why]")[1][:200])


if __name__ == "__main__":
    main()
