package outbox_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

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
}
