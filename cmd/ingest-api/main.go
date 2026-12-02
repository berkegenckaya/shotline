// Command ingest-api receives sessions and shots from launch monitors.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/ingest"
	"github.com/berkegenckaya/shotline/internal/live"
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
	secret := []byte(cfg.LiveTokenSecret)
	if len(secret) == 0 {
		// Fine on a laptop. With several instances each would reject the
		// others' tokens, so deployments must set LIVE_TOKEN_SECRET.
		log.Warn("LIVE_TOKEN_SECRET not set; using a random secret, watch tokens die with this process")
		secret = make([]byte, 32)
		_, _ = rand.Read(secret)
	}

	ingestSvc := ingest.NewService(db)
	statsSvc := stats.NewService(db)
	hub := live.NewHub(log, live.DefaultBuffer)
	ingest.NewHandler(ingestSvc, log).Register(mux)
	stats.NewHandler(statsSvc, log).Register(mux, ingestSvc)
	live.NewHandler(hub, statsSvc, auth.NewTokens(auth.PurposeWatch, secret, time.Hour), log, ctx.Done()).Register(mux, ingestSvc)
	mux.HandleFunc("/", httpx.NotFound)

	handler := httpx.Chain(mux,
		httpx.WithRequestID,
		httpx.AccessLog(log),
		httpx.Recover(log),
	)

	// Both run until ctx is cancelled; if either fails, gctx cancels the other.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return hub.Listen(gctx, db, events.ShotProcessedChannel, events.SessionSummaryChannel)
	})
	g.Go(func() error {
		return httpx.Serve(gctx, httpx.NewServer(cfg.HTTPAddr, handler), cfg.ShutdownTimeout, log)
	})
	return g.Wait()
}
