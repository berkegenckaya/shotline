// Command ingest-api receives sessions and shots from launch monitors.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/berkegenckaya/shotline/internal/ingest"
	"github.com/berkegenckaya/shotline/internal/platform/config"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/platform/postgres"
	"github.com/berkegenckaya/shotline/internal/platform/telemetry"
	"github.com/berkegenckaya/shotline/internal/stats"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ingest-api:", err)
		os.Exit(1)
	}
}

// run holds the real main so deferred cleanup always executes;
// os.Exit in main would skip defers.
func run() error {
	// ctx is cancelled on SIGINT (Ctrl+C) or SIGTERM (Cloud Run / Kubernetes
	// stopping the container). Everything below shuts down from this one signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("ingest-api")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := telemetry.NewLogger(os.Stdout, cfg.ServiceName, cfg.LogLevel)

	db, err := postgres.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpx.Liveness)
	mux.Handle("GET /readyz", httpx.Readiness(map[string]httpx.Check{
		"postgres": db.Ping,
	}))
	ingestSvc := ingest.NewService(db)
	ingest.NewHandler(ingestSvc, log).Register(mux)
	stats.NewHandler(stats.NewService(db), log).Register(mux, ingestSvc)
	mux.HandleFunc("/", httpx.NotFound)

	handler := httpx.Chain(mux,
		httpx.WithRequestID,
		httpx.AccessLog(log),
		httpx.Recover(log),
	)

	srv := httpx.NewServer(cfg.HTTPAddr, handler)
	return httpx.Serve(ctx, srv, cfg.ShutdownTimeout, log)
}
