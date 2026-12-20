FROM jenkins/jenkins:lts-jdk17
RUN jenkins-plugin-cli --plugins workflow-aggregator junit git pipeline-stage-view cloudbees-folder
# Local testing only: no setup wizard, no authentication.
ENV JAVA_OPTS="-Djenkins.install.runSetupWizard=false"
