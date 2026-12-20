// Command jenkins-testops-exporter exposes TestOps / Quality Engineering
// metrics of Jenkins pipelines (test results, flakiness, stage timings) in
// Prometheus and OpenMetrics format.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/srbarrios/jenkins-testops-exporter/internal/collector"
	"github.com/srbarrios/jenkins-testops-exporter/internal/config"
	"github.com/srbarrios/jenkins-testops-exporter/internal/jenkins"
)

// version is set at build time: -ldflags "-X main.version=1.2.3".
var version = "dev"

func main() {
	cfgPath := flag.String("config", "config.yaml", "path to the YAML configuration")
	level := flag.String("log.level", "info", "log level: debug, info, warn, error")
	check := flag.Bool("check-config", false, "validate the configuration, print the label schema and exit")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()

	if *showVersion {
		fmt.Println("jenkins-testops-exporter", version)
		return
	}

	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(*level)); err != nil {
		fmt.Fprintln(os.Stderr, "invalid -log.level:", err)
		os.Exit(2)
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: lvl}))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		log.Error("cannot load configuration", "path", *cfgPath, "err", err)
		os.Exit(1)
	}
	if *check {
		fmt.Printf("configuration OK: %d rule(s), custom labels %v\n", len(cfg.Rules), cfg.LabelNames())
		return
	}

	cli, err := jenkins.New(jenkins.Options{
		BaseURL: cfg.Jenkins.URL, User: cfg.Jenkins.User, Token: cfg.Jenkins.Token,
		Timeout: cfg.Jenkins.Timeout, InsecureSkipVerify: cfg.Jenkins.InsecureSkipVerify, CAFile: cfg.Jenkins.CAFile,
		UserAgent: "jenkins-testops-exporter/" + version,
	})
	if err != nil {
		log.Error("cannot create Jenkins client", "err", err)
		os.Exit(1)
	}
	if cfg.Jenkins.InsecureSkipVerify {
		log.Warn("TLS verification is disabled (jenkins.insecure_skip_verify)")
	}
	col, err := collector.New(cfg, cli, version, log)
	if err != nil {
		log.Error("cannot create collector", "err", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var ready atomic.Bool
	go func() {
		// Mark ready after the first poll so Prometheus never scrapes an empty exporter.
		if err := col.Poll(ctx); err != nil {
			log.Warn("first poll finished with errors", "err", err)
		}
		ready.Store(true)
		col.Run(ctx)
	}()

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(col.Registry(), promhttp.HandlerOpts{EnableOpenMetrics: true}))
	mux.Handle("/api/v1/tests", col.TestsHandler())
	mux.HandleFunc("/-/healthy", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "ok") })
	mux.HandleFunc("/-/ready", func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "first poll not finished", http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "<html><body><h1>jenkins-testops-exporter %s</h1><a href=\"/metrics\">metrics</a> · <a href=\"/api/v1/tests\">tests</a></body></html>", version)
	})
	srv := &http.Server{Addr: cfg.Listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdown)
	}()
	log.Info("serving metrics", "listen", cfg.Listen, "jenkins", cfg.Jenkins.URL, "version", version)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("http server failed", "err", err)
		os.Exit(1)
	}
}
