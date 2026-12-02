package outbox_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/berkegenckaya/shotline/internal/outbox"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// fakePublisher records what was published and can fail on demand.
type fakePublisher struct {
	mu        sync.Mutex
	published []string // payloads, in publish order
	failOn    map[string]bool
}

func (f *fakePublisher) Publish(_ context.Context, _, _ string, data []byte, _ map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failOn[string(data)] {
		return errors.New("pubsub unavailable")
	}
	f.published = append(f.published, string(data))
	return nil
}

func insert(t *testing.T, pool *pgxpool.Pool, key, payload string) {
	t.Helper()
	err := db.New(pool).InsertOutbox(context.Background(), db.InsertOutboxParams{
		Topic: "shots.recorded", OrderingKey: key, Payload: []byte(payload), Attributes: []byte(`{}`),
	})
	if err != nil {
		t.Fatal(err)
	}
}

func pending(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM outbox WHERE published_at IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func truncate(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `TRUNCATE outbox`); err != nil {
		t.Fatal(err)
	}
}

func TestRelay(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()

	t.Run("publishes in insertion order and marks rows", func(t *testing.T) {
		truncate(t, pool)
		for i := 1; i <= 3; i++ {
			insert(t, pool, "session-a", fmt.Sprintf(`{"n":%d}`, i))
		}
		pub := &fakePublisher{}
		if _, err := outbox.New(pool, pub, quiet).PublishBatch(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{`{"n": 1}`, `{"n": 2}`, `{"n": 3}`} // jsonb normalizes spacing
		if fmt.Sprint(pub.published) != fmt.Sprint(want) {
			t.Fatalf("published %v, want %v", pub.published, want)
		}
		if n := pending(t, pool); n != 0 {
			t.Fatalf("%d rows still pending", n)
		}
	})

	t.Run("a failure holds back its own key but not others", func(t *testing.T) {
		truncate(t, pool)
		insert(t, pool, "session-a", `{"a":1}`)
		insert(t, pool, "session-a", `{"a":2}`)
		insert(t, pool, "session-b", `{"b":1}`)

		pub := &fakePublisher{failOn: map[string]bool{`{"a": 1}`: true}}
		relay := outbox.New(pool, pub, quiet)
		if _, err := relay.PublishBatch(ctx); err != nil {
			t.Fatal(err)
		}
		// a:2 must not overtake a:1; b is unaffected.
		if fmt.Sprint(pub.published) != fmt.Sprint([]string{`{"b": 1}`}) {
			t.Fatalf("published %v", pub.published)
		}

		var attempts int
		var lastErr string
		if err := pool.QueryRow(ctx, `SELECT attempts, last_error FROM outbox WHERE payload = '{"a":1}'`).
			Scan(&attempts, &lastErr); err != nil {
			t.Fatal(err)
		}
		if attempts != 1 || lastErr != "pubsub unavailable" {
			t.Fatalf("attempts=%d last_error=%q", attempts, lastErr)
		}

		// Pub/Sub recovers: the next batch delivers a:1 then a:2, in order.
		pub.failOn = nil
		if _, err := relay.PublishBatch(ctx); err != nil {
			t.Fatal(err)
		}
		want := []string{`{"b": 1}`, `{"a": 1}`, `{"a": 2}`}
		if fmt.Sprint(pub.published) != fmt.Sprint(want) {
			t.Fatalf("published %v, want %v", pub.published, want)
		}
	})

	t.Run("concurrent relays never publish a row twice", func(t *testing.T) {
		truncate(t, pool)
		for i := range 500 {
			insert(t, pool, fmt.Sprintf("session-%d", i%20), fmt.Sprintf(`{"n":%d}`, i))
		}
		pub := &fakePublisher{}

		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				relay := outbox.New(pool, pub, quiet)
				relay.BatchSize = 25
				for {
					n, err := relay.PublishBatch(ctx)
					if err != nil {
						t.Error(err)
						return
					}
					if n == 0 {
						return
					}
				}
			})
		}
		wg.Wait()

		seen := map[string]int{}
		for _, p := range pub.published {
			seen[p]++
		}
		if len(pub.published) != 500 || len(seen) != 500 {
			t.Fatalf("published %d messages, %d distinct; want 500 and 500", len(pub.published), len(seen))
		}
	})
	t.Run("the batch span links to each row's trace", func(t *testing.T) {
		truncate(t, pool)
		rec := tracetest.NewSpanRecorder()
		tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
		otel.SetTracerProvider(tp)
		otel.SetTextMapPropagator(propagation.TraceContext{})
		t.Cleanup(func() {
			otel.SetTracerProvider(noop.NewTracerProvider())
			otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator())
		})

		// Two requests, each writing one row with its own traceparent.
		var traces []trace.TraceID
		for i := range 2 {
			reqCtx, span := tp.Tracer("test").Start(ctx, "request")
			attrs := map[string]string{}
			otel.GetTextMapPropagator().Inject(reqCtx, propagation.MapCarrier(attrs))
			span.End()
			traces = append(traces, span.SpanContext().TraceID())

			b, _ := json.Marshal(attrs)
			if err := db.New(pool).InsertOutbox(ctx, db.InsertOutboxParams{
				Topic: "shots.recorded", OrderingKey: fmt.Sprint(i), Payload: []byte(`{}`), Attributes: b,
			}); err != nil {
				t.Fatal(err)
			}
		}

		if _, err := outbox.New(pool, &fakePublisher{}, quiet).PublishBatch(ctx); err != nil {
			t.Fatal(err)
		}

		var batch sdktrace.ReadOnlySpan
		for _, s := range rec.Ended() {
			if s.Name() == "outbox publish" {
				batch = s
			}
		}
		if batch == nil {
			t.Fatal("no outbox publish span")
		}
		// Neither request is its parent: the batch serves both.
		if batch.Parent().IsValid() {
			t.Errorf("batch span has a parent %v; want a root span", batch.Parent().TraceID())
		}
		var linked []trace.TraceID
		for _, l := range batch.Links() {
			linked = append(linked, l.SpanContext.TraceID())
		}
		if fmt.Sprint(linked) != fmt.Sprint(traces) {
			t.Errorf("links to %v, want %v", linked, traces)
		}
	})
}
