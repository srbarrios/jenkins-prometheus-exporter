.PHONY: build test vet fmt dashboards rules demo demo-down real-jenkins

build:
	go build -o bin/jenkins-testops-exporter ./cmd/jenkins-testops-exporter

test:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w .

dashboards:
	python3 hack/gen_dashboards.py

rules:
	docker run --rm --entrypoint promtool -v "$(CURDIR)/alerts:/a:ro" prom/prometheus:latest check rules /a/testops.rules.yml

# A real, throwaway Jenkins on http://localhost:8081 with seeded builds (stop it with: docker rm -f rj)
real-jenkins:
	docker build -t realjenkins-test hack/real-jenkins
	docker run -d --name rj -p 127.0.0.1:8081:8080 realjenkins-test
	python3 hack/real-jenkins/seed.py

# Simulated Jenkins + exporter + Prometheus + Grafana on http://localhost:3000
demo:
	docker compose -f deploy/docker-compose.yml up --build

demo-down:
	docker compose -f deploy/docker-compose.yml down -v
