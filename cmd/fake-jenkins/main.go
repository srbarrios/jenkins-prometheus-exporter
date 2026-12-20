// Command fake-jenkins serves a simulated Jenkins with generated test results.
// It exists so you can try the exporter and the Grafana dashboards without a
// real Jenkins: `docker compose -f deploy/docker-compose.yml up`.
package main

import (
	"flag"
	"log"
	"net/http"
	"time"

	"github.com/srbarrios/jenkins-prometheus-exporter/internal/fakejenkins"
)

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	every := flag.Duration("interval", 30*time.Second, "create a new build for every job this often")
	history := flag.Int("history", 60, "builds to pre-generate per job")
	seed := flag.Int64("seed", 42, "random seed")
	flag.Parse()

	srv := fakejenkins.New()
	demo := fakejenkins.NewDemo(srv, *seed)
	demo.Seed(*history, 2*time.Hour)
	go func() {
		for t := range time.Tick(*every) {
			demo.Tick(t)
		}
	}()
	log.Printf("fake Jenkins on %s with jobs %v", *addr, srv.Jobs())
	log.Fatal(http.ListenAndServe(*addr, srv))
}
