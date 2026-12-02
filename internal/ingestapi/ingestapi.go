// Package ingestapi is the ingest-api service: it receives sessions and
// shots from launch monitors and serves the read API, the live view and
// the coach chat. Its wiring lives here rather than in package main so
// that more than one entrypoint can start it (see cmd/server).
package ingestapi

import (
	"cmp"
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/openai/openai-go/v3"
	"golang.org/x/sync/errgroup"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/demo"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/ingest"
	"github.com/berkegenckaya/shotline/internal/live"
	"github.com/berkegenckaya/shotline/internal/platform/config"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/platform/postgres"
	"github.com/berkegenckaya/shotline/internal/platform/telemetry"
	"github.com/berkegenckaya/shotline/internal/stats"
	"github.com/berkegenckaya/shotline/openapi"
)

// Run starts the service and blocks until SIGINT or SIGTERM, then shuts
// down gracefully. It returns instead of exiting so deferred cleanup
// always executes; os.Exit would skip defers.
func Run() error {
	// ctx is cancelled on SIGINT (Ctrl+C) or SIGTERM (Cloud Run / Kubernetes
	// stopping the container). Everything below shuts down from this one signal.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load("ingest-api")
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

	db, err := postgres.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer db.Close()

	secret := []byte(cfg.LiveTokenSecret)
	if len(secret) == 0 {
		// Fine on a laptop. With several instances each would reject the
		// others' tokens, so deployments must set LIVE_TOKEN_SECRET.
		log.Warn("LIVE_TOKEN_SECRET not set; using a random secret, watch tokens die with this process")
		secret = make([]byte, 32)
		_, _ = rand.Read(secret)
	}

	chatModel, err := newChatModel(log)
	if err != nil {
		return err
	}
	daily, err := chatDailyLimits()
	if err != nil {
		return err
	}
	demoSession, ok, err := demo.SessionFromEnv()
	if err != nil {
		return err
	}
	var demoPtr *demo.Session
	if ok {
		demoPtr = &demoSession
	}

	hub := live.NewHub(log, live.DefaultBuffer)
	mux := http.NewServeMux()
	register(mux, deps{
		db: db, hub: hub, secret: secret, chatModel: chatModel, daily: daily,
		demo: demoPtr, done: ctx.Done(), log: log,
	})

	handler := httpx.Chain(httpx.NameSpanByRoute(mux),
		httpx.Trace(cfg.ServiceName),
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

// newChatModel picks the model behind the coach chat with the same
// settings as the processor's coach: COACH ("openai" or "fake"; unset
// means openai when OPENAI_API_KEY is set), COACH_MODEL and the
// COACH_PRICE_IN/OUT prices that the per-answer cost limit is counted in.
func newChatModel(log *slog.Logger) (chat.Model, error) {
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
		if price == (coach.Price{}) {
			log.Warn("chat: COACH_PRICE_IN/OUT not set; answers are not cost-limited")
		}
		model := cmp.Or(os.Getenv("COACH_MODEL"), coach.DefaultModel)
		log.Info("chat", "kind", kind, "model", model)
		return chat.NewOpenAI(openai.NewClient(), model, price), nil // reads OPENAI_API_KEY
	case "fake":
		log.Warn("chat: using the offline coach; set OPENAI_API_KEY for real answers")
		return chat.Fake{}, nil
	default:
		return nil, fmt.Errorf("COACH: unknown coach %q (want openai or fake)", kind)
	}
}

// chatDailyLimits reads CHAT_DAILY_QUESTIONS (default 50) and
// CHAT_DAILY_COST_USD (default 1.00) per athlete per UTC day; 0 turns a
// limit off.
func chatDailyLimits() (chat.DailyLimits, error) {
	l := chat.DailyLimits{Questions: 50, CostUSD: 1.00}
	if v := os.Getenv("CHAT_DAILY_QUESTIONS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return l, fmt.Errorf("CHAT_DAILY_QUESTIONS: want a non-negative integer, got %q", v)
		}
		l.Questions = n
	}
	if v := os.Getenv("CHAT_DAILY_COST_USD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil || !(f >= 0) {
			return l, fmt.Errorf("CHAT_DAILY_COST_USD: want a non-negative number, got %q", v)
		}
		l.CostUSD = f
	}
	return l, nil
}

// deps is what the routes are built from.
type deps struct {
	db        *pgxpool.Pool
	hub       *live.Hub
	secret    []byte // signs watch and chat tokens
	chatModel chat.Model
	daily     chat.DailyLimits
	demo      *demo.Session // nil: no demo configured
	done      <-chan struct{}
	log       *slog.Logger
}

// register mounts every route of the service on r. The routes are
// described in openapi/openapi.yaml; a test keeps the two in step.
func register(r httpx.Router, d deps) {
	r.HandleFunc("GET /openapi.yaml", openapi.Serve)
	r.HandleFunc("GET /healthz", httpx.Liveness)
	r.Handle("GET /readyz", httpx.Readiness(map[string]httpx.Check{
		"postgres": d.db.Ping,
	}))

	ingestSvc := ingest.NewService(d.db)
	statsSvc := stats.NewService(d.db)
	ingest.NewHandler(ingestSvc, d.log).Register(r)
	stats.NewHandler(statsSvc, d.log).Register(r, ingestSvc)
	watchTokens := auth.NewTokens(auth.PurposeWatch, d.secret, time.Hour)
	live.NewHandler(d.hub, statsSvc, watchTokens, d.log, d.done).Register(r, ingestSvc)
	agent := chat.NewAgent(d.chatModel, chat.NewTools(statsSvc), chat.DefaultLimits(), d.log)
	// Same secret as watch tokens: the purpose in each signature keeps the
	// two kinds apart.
	chatTokens := auth.NewTokens(auth.PurposeChat, d.secret, time.Hour)
	chat.NewHandler(agent, chat.NewStore(d.db), chatTokens, d.daily, d.log).Register(r, ingestSvc)
	demo.NewHandler(statsSvc, watchTokens, chatTokens, d.demo, d.log).Register(r)
	r.HandleFunc("/", httpx.NotFound)
}
