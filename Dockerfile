FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/jenkins-testops-exporter ./cmd/jenkins-testops-exporter \
 && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o /out/fake-jenkins ./cmd/fake-jenkins

# Simulated Jenkins used by the demo (deploy/docker-compose.yml).
FROM gcr.io/distroless/static-debian12:nonroot AS fake-jenkins
COPY --from=build /out/fake-jenkins /fake-jenkins
EXPOSE 8080
ENTRYPOINT ["/fake-jenkins"]

# The exporter: this is the last stage, so it is what `docker build .` produces.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/jenkins-testops-exporter /jenkins-testops-exporter
EXPOSE 9118
ENTRYPOINT ["/jenkins-testops-exporter"]
CMD ["-config=/etc/jenkins-testops-exporter/config.yaml"]
