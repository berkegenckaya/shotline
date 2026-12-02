// Command processor relays outbox events to Pub/Sub and consumes them.
//
// It runs three things side by side in one process:
//   - the outbox relay (Postgres -> Pub/Sub)
//   - the shots consumer (Pub/Sub -> flight metrics)
//   - a small HTTP server for health checks (Cloud Run requires a port)
//
// The relay lives here rather than in ingest-api because Cloud Run throttles
// CPU outside of requests for request-driven services; the processor runs
// with always-on CPU, which background loops need.
package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"

	"cloud.google.com/go/pubsub/v2"
	"golang.org/x/sync/errgroup"

	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/outbox"
	"github.com/berkegenckaya/shotline/internal/platform/config"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/platform/postgres"
	ps "github.com/berkegenckaya/shotline/internal/platform/pubsub"
	"github.com/berkegenckaya/shotline/internal/platform/telemetry"
	"github.com/berkegenckaya/shotline/internal/processor"
)

const shotsSubscription = "processor.shots"

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "processor:", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("processor")
	if err != nil {
		return fmt.Errorf("config: %w", err)
	}
	log := telemetry.NewLogger(os.Stdout, cfg.ServiceName, cfg.LogLevel)

	maxOutstanding := 50
	if v := os.Getenv("MAX_OUTSTANDING"); v != "" {
		if maxOutstanding, err = strconv.Atoi(v); err != nil {
			return fmt.Errorf("MAX_OUTSTANDING: %w", err)
		}
	}

	pool, err := postgres.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	client, err := pubsub.NewClient(ctx, cfg.GCPProjectID)
	if err != nil {
		return fmt.Errorf("pubsub client: %w", err)
	}
	defer func() { _ = client.Close() }()

	// Locally (emulator) create topics/subscriptions on start; in GCP,
	// Terraform owns them and the service account cannot create them.
	if os.Getenv("PUBSUB_EMULATOR_HOST") != "" {
		if err := ps.EnsureTopology(ctx, client,
			[]string{events.TopicShotRecorded, events.TopicSessionClosed},
			[]ps.Subscription{{ID: shotsSubscription, Topic: events.TopicShotRecorded}},
		); err != nil {
			return err
		}
	}

	publisher := ps.NewPublisher(client)
	defer publisher.Stop()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpx.Liveness)
	mux.Handle("GET /readyz", httpx.Readiness(map[string]httpx.Check{"postgres": pool.Ping}))
	srv := httpx.NewServer(cfg.HTTPAddr, httpx.Chain(mux, httpx.Recover(log)))

	// errgroup runs each function in its own goroutine. If one returns an
	// error, gctx is cancelled so the others stop too; Wait returns the
	// first error once all of them have finished.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return outbox.New(pool, publisher, log).Run(gctx)
	})
	g.Go(func() error {
		shots := processor.NewShots(pool, log)
		return ps.Consume(gctx, client, shotsSubscription,
			ps.ConsumeOptions{MaxOutstanding: maxOutstanding}, shots.Handle, log)
	})
	g.Go(func() error {
		return httpx.Serve(gctx, srv, cfg.ShutdownTimeout, log)
	})
	return g.Wait()
}
