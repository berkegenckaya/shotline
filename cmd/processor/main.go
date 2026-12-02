// Command processor relays outbox events to the message broker (Pub/Sub,
// or Vercel Queues for the hosted demo: see BROKER) and consumes them.
//
// It runs four things side by side in one process:
//   - the outbox relay (Postgres -> Pub/Sub)
//   - the shots consumer (Pub/Sub -> flight metrics)
//   - the sessions consumer (closed session -> coaching summary)
//   - a small HTTP server for health checks (Cloud Run requires a port)
//
// The relay lives here rather than in ingest-api because Cloud Run throttles
// CPU outside of requests for request-driven services; the processor runs
// with always-on CPU, which background loops need.
package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"cloud.google.com/go/pubsub/v2"
	"github.com/openai/openai-go/v3"
	"golang.org/x/sync/errgroup"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/messaging"
	"github.com/berkegenckaya/shotline/internal/outbox"
	"github.com/berkegenckaya/shotline/internal/platform/config"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/platform/postgres"
	ps "github.com/berkegenckaya/shotline/internal/platform/pubsub"
	"github.com/berkegenckaya/shotline/internal/platform/telemetry"
	"github.com/berkegenckaya/shotline/internal/platform/vqueue"
	"github.com/berkegenckaya/shotline/internal/processor"
)

const (
	shotsSubscription    = "processor.shots"
	sessionsSubscription = "processor.sessions"
)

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
	log := telemetry.NewLogger(os.Stdout, cfg.ServiceName, cfg.GCPProjectID, cfg.LogLevel)

	shutdownTracing, err := telemetry.SetupTracing(ctx, cfg.ServiceName)
	if err != nil {
		return fmt.Errorf("tracing: %w", err)
	}
	defer func() {
		// ctx is already cancelled here; give the exporter its own deadline
		// to flush the last spans.
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTracing(sctx); err != nil {
			log.Warn("flushing traces failed", "err", err)
		}
	}()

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

	brk, err := newBroker(ctx, cfg.GCPProjectID, log)
	if err != nil {
		return err
	}
	defer brk.close()

	coachImpl, err := newCoach(log)
	if err != nil {
		return err
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", httpx.Liveness)
	mux.Handle("GET /readyz", httpx.Readiness(map[string]httpx.Check{"postgres": pool.Ping}))
	srv := httpx.NewServer(cfg.HTTPAddr, httpx.Chain(httpx.NameSpanByRoute(mux), httpx.Trace(cfg.ServiceName), httpx.Recover(log)))

	// errgroup runs each function in its own goroutine. If one returns an
	// error, gctx is cancelled so the others stop too; Wait returns the
	// first error once all of them have finished.
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error {
		return outbox.New(pool, brk.publisher, log).Run(gctx)
	})
	g.Go(func() error {
		shots := processor.NewShots(pool, log)
		return brk.consume(gctx, events.TopicShotRecorded, shotsSubscription, maxOutstanding, shots.Handle)
	})
	g.Go(func() error {
		// Few at a time: each message is a model call of several seconds.
		sessions := processor.NewSessions(pool, coachImpl, log)
		return brk.consume(gctx, events.TopicSessionClosed, sessionsSubscription, 4, sessions.Handle)
	})
	g.Go(func() error {
		return httpx.Serve(gctx, srv, cfg.ShutdownTimeout, log)
	})
	return g.Wait()
}

// broker is what the processor needs from a message broker: a publisher
// for the outbox relay and a way to consume a topic as a named consumer.
type broker struct {
	publisher outbox.Publisher
	consume   func(ctx context.Context, topic, consumer string, maxOutstanding int, h messaging.Handler) error
	close     func()
}

// newBroker picks the broker from BROKER: "pubsub" (the default; the
// emulator locally, GCP Pub/Sub in production) or "vercel" (Vercel Queues,
// used by the free hosted demo; region from VQS_REGION, default fra1).
func newBroker(ctx context.Context, projectID string, log *slog.Logger) (broker, error) {
	switch kind := cmp.Or(os.Getenv("BROKER"), "pubsub"); kind {
	case "pubsub":
		client, err := pubsub.NewClient(ctx, projectID)
		if err != nil {
			return broker{}, fmt.Errorf("pubsub client: %w", err)
		}
		// Locally (emulator) create topics/subscriptions on start; in GCP,
		// Terraform owns them and the service account cannot create them.
		if os.Getenv("PUBSUB_EMULATOR_HOST") != "" {
			if err := ps.EnsureTopology(ctx, client,
				[]string{events.TopicShotRecorded, events.TopicSessionClosed},
				[]ps.Subscription{
					{ID: shotsSubscription, Topic: events.TopicShotRecorded},
					{ID: sessionsSubscription, Topic: events.TopicSessionClosed},
				},
			); err != nil {
				_ = client.Close()
				return broker{}, err
			}
		}
		pub := ps.NewPublisher(client)
		return broker{
			publisher: pub,
			// On Pub/Sub the consumer is a subscription, which Terraform
			// (or EnsureTopology) has already tied to its topic.
			consume: func(ctx context.Context, _, consumer string, maxOutstanding int, h messaging.Handler) error {
				return ps.Consume(ctx, client, consumer,
					ps.ConsumeOptions{MaxOutstanding: maxOutstanding, DeadLetter: pub}, h, log)
			},
			close: func() { pub.Stop(); _ = client.Close() },
		}, nil
	case "vercel":
		region := cmp.Or(os.Getenv("VQS_REGION"), "fra1")
		client := vqueue.New(region)
		log.Info("broker", "kind", kind, "region", region)
		return broker{
			publisher: client,
			// On Vercel Queues the consumer is a consumer group of the topic.
			consume: func(ctx context.Context, topic, consumer string, maxOutstanding int, h messaging.Handler) error {
				return vqueue.Consume(ctx, client, topic, consumer,
					vqueue.ConsumeOptions{MaxOutstanding: maxOutstanding}, h, log)
			},
			close: func() {},
		}, nil
	default:
		return broker{}, fmt.Errorf("BROKER: unknown broker %q (want pubsub or vercel)", kind)
	}
}

// newCoach picks the coach from COACH: "openai" or "fake". Unset, it is
// "openai" when OPENAI_API_KEY is set and "fake" otherwise, so the project
// runs locally without a key. COACH_MODEL overrides coach.DefaultModel; prices
// (USD per million tokens) come from COACH_PRICE_IN and COACH_PRICE_OUT.
func newCoach(log *slog.Logger) (coach.Coach, error) {
	kind := os.Getenv("COACH")
	if kind == "" {
		kind = "fake"
		if os.Getenv("OPENAI_API_KEY") != "" {
			kind = "openai"
		}
	}
	switch kind {
	case "openai":
		price, err := coach.PriceFromEnv(os.Getenv)
		if err != nil {
			return nil, err
		}
		model := cmp.Or(os.Getenv("COACH_MODEL"), coach.DefaultModel)
		c := coach.NewOpenAI(openai.NewClient(), model, price) // reads OPENAI_API_KEY
		if price == (coach.Price{}) {
			log.Warn("coach: COACH_PRICE_IN/OUT not set; call costs will be logged as unknown")
		}
		log.Info("coach", "kind", kind, "model", model)
		return c, nil
	case "fake":
		log.Warn("coach: using the fake coach; set OPENAI_API_KEY for real summaries")
		return coach.Fake{}, nil
	default:
		return nil, fmt.Errorf("COACH: unknown coach %q (want openai or fake)", kind)
	}
}
