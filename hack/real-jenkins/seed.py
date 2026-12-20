#!/usr/bin/env python3
"""Seed a local, real Jenkins with a pipeline that publishes real JUnit XML.

It proves the exporter against the genuine Jenkins API (the unit tests use a
fake one). The builds are designed so the expected metrics are known:

  build  REV  failing       expected
  1      r1   testLogin     first failure
  2      r1   -             pass<->fail on the same revision: flaky +1
  3      r1   testLogin     flaky +1
  4      r2   -             new code, fail->pass is a fix: not flaky
  5      r2   testCheckout  same revision flip: flaky +1

Usage:
  docker build -t realjenkins-test hack/real-jenkins
  docker run -d --name rj -p 127.0.0.1:8081:8080 realjenkins-test
  python3 hack/real-jenkins/seed.py            # waits for Jenkins, creates job, runs 5 builds
  jenkins-testops-exporter -config <config pointing at http://localhost:8081>
"""
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
from xml.sax.saxutils import escape

BASE = sys.argv[1] if len(sys.argv) > 1 else "http://localhost:8081"
CRUMB = {}


def crumb():
    if not CRUMB:
        r = urllib.request.urlopen(BASE + "/crumbIssuer/api/json", timeout=30)
        j = json.loads(r.read())
        CRUMB[j["crumbRequestField"]] = j["crumb"]
        CRUMB["_cookie"] = r.headers.get("Set-Cookie", "").split(";")[0]
    return CRUMB


def req(path, data=None, headers=None, method=None):
    headers = dict(headers or {})
    if data is not None or method == "POST":
        c = dict(crumb())
        cookie = c.pop("_cookie", "")
        headers.update(c)
        if cookie:
            headers["Cookie"] = cookie
    r = urllib.request.Request(BASE + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(r, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as e:
        return e.code, e.read()


PIPELINE = r'''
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
              ? "<testcase classname=\"e2e.Shop\" name=\"${n}\" time=\"2.5\"><failure message=\"boom\">trace</failure></testcase>"
              : "<testcase classname=\"e2e.Shop\" name=\"${n}\" time=\"0.5\"/>" }.join('')
          writeFile file: 'results/r.xml', text: "<testsuite name=\"e2e.Shop\" tests=\"3\" failures=\"${failing.findAll{it}.size()}\">${cases}</testsuite>"
        }
        junit 'results/*.xml'
      }
    }
    stage('Teardown') { steps { sleep 1 } }
  }
}
'''

PARAMS = [("VERSION", "1.0"), ("ENVIRONMENT", "qa"), ("REV", "r1"), ("FAILING", "")]
PARAM_XML = "".join(
    "<hudson.model.StringParameterDefinition><name>%s</name><defaultValue>%s</defaultValue></hudson.model.StringParameterDefinition>" % p
    for p in PARAMS)
JOB_XML = (
    '<?xml version="1.0"?><flow-definition plugin="workflow-job"><description/><keepDependencies>false</keepDependencies>'
    "<properties><hudson.model.ParametersDefinitionProperty><parameterDefinitions>%s</parameterDefinitions>"
    "</hudson.model.ParametersDefinitionProperty></properties>"
    '<definition class="org.jenkinsci.plugins.workflow.cps.CpsFlowDefinition" plugin="workflow-cps">'
    "<script>%s</script><sandbox>true</sandbox></definition><triggers/></flow-definition>" % (PARAM_XML, escape(PIPELINE)))
FOLDER_XML = '<?xml version="1.0"?><com.cloudbees.hudson.plugins.folder.Folder plugin="cloudbees-folder"><description/></com.cloudbees.hudson.plugins.folder.Folder>'

RUNS = [
    dict(VERSION="1.0", ENVIRONMENT="qa", REV="r1", FAILING="testLogin"),
    dict(VERSION="1.0", ENVIRONMENT="qa", REV="r1", FAILING=""),
    dict(VERSION="1.0", ENVIRONMENT="qa", REV="r1", FAILING="testLogin"),
    dict(VERSION="1.1", ENVIRONMENT="staging", REV="r2", FAILING=""),
    dict(VERSION="1.1", ENVIRONMENT="staging", REV="r2", FAILING="testCheckout"),
]


def main():
    print("waiting for Jenkins at", BASE)
    for _ in range(120):
        try:
            if urllib.request.urlopen(BASE + "/api/json", timeout=5).status == 200:
                break
        except Exception:
            time.sleep(3)
    xml = {"Content-Type": "application/xml"}
    req("/createItem?name=shop", FOLDER_XML.encode(), xml)                      # 400 if it already exists
    req("/job/shop/createItem?name=e2e-nightly", JOB_XML.encode(), xml)
    print("job configured:", req("/job/shop/job/e2e-nightly/config.xml", JOB_XML.encode(), xml)[0])
    for i, params in enumerate(RUNS, 1):
        req("/job/shop/job/e2e-nightly/buildWithParameters?" + urllib.parse.urlencode(params), b"", method="POST")
        for _ in range(90):
            time.sleep(2)
            st, body = req("/job/shop/job/e2e-nightly/%d/api/json?tree=building,result" % i)
            if st == 200 and not json.loads(body)["building"]:
                print("build", i, json.loads(body)["result"])
                break
        else:
            sys.exit("build %d did not finish" % i)


if __name__ == "__main__":
    main()
