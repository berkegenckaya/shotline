package live_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/live"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// recv waits briefly for one event; ok is false if none came or C was closed.
func recv(t *testing.T, s *live.Subscription) (live.Event, bool) {
	t.Helper()
	select {
	case ev, open := <-s.C:
		return ev, open
	case <-time.After(2 * time.Second):
		return live.Event{}, false
	}
}

func TestHubFanOut(t *testing.T) {
	hub := live.NewHub(quiet, 4)
	session, otherSession := uuid.New(), uuid.New()

	a := hub.Subscribe(session)
	b := hub.Subscribe(session)
	other := hub.Subscribe(otherSession)
	defer a.Close()
	defer b.Close()
	defer other.Close()

	ev := live.Event{SessionID: session, ShotID: uuid.New()}
	hub.Publish(ev)

	for name, s := range map[string]*live.Subscription{"a": a, "b": b} {
		if got, ok := recv(t, s); !ok || got != ev {
			t.Errorf("subscriber %s got %v (ok=%v), want %v", name, got, ok, ev)
		}
	}
	select {
	case got := <-other.C:
		t.Errorf("subscriber of another session got %v", got)
	default: // nothing waiting: correct
	}
}

func TestHubDropsSlowSubscriber(t *testing.T) {
	hub := live.NewHub(quiet, 2)
	session := uuid.New()

	slow := hub.Subscribe(session) // never reads
	fast := hub.Subscribe(session)
	defer fast.Close()

	// The fast subscriber drains every event as it arrives; the slow one's
	// buffer of 2 overflows on the third.
	for i := range 5 {
		hub.Publish(live.Event{SessionID: session, ShotID: uuid.New()})
		if _, ok := recv(t, fast); !ok {
			t.Fatalf("fast subscriber missed event %d", i)
		}
	}

	// The slow subscriber gets what fit in its buffer, then a closed channel:
	// that is its signal to reconnect and catch up from the database.
	for i := range 2 {
		if _, ok := recv(t, slow); !ok {
			t.Fatalf("slow subscriber lost buffered event %d", i)
		}
	}
	if _, open := <-slow.C; open {
		t.Fatal("slow subscriber's channel still open, want closed")
	}
	if n := hub.Subscribers(session); n != 1 {
		t.Errorf("subscribers = %d, want 1 (only the fast one)", n)
	}

	slow.Close() // closing after being dropped must not panic
}

func TestHubCloseCleansUp(t *testing.T) {
	hub := live.NewHub(quiet, 1)
	session := uuid.New()
	s := hub.Subscribe(session)

	s.Close()
	s.Close() // second close is a no-op, not a "close of closed channel" panic

	if n := hub.Subscribers(session); n != 0 {
		t.Errorf("subscribers = %d after close, want 0", n)
	}
	hub.Publish(live.Event{SessionID: session}) // publishing to nobody is fine
}

// Run with -race: subscribers come and go while events are published.
func TestHubConcurrentUse(t *testing.T) {
	hub := live.NewHub(quiet, 1)
	session := uuid.New()
	var wg sync.WaitGroup

	for range 20 {
		wg.Go(func() {
			s := hub.Subscribe(session)
			for range 10 {
				select {
				case <-s.C:
				default:
				}
			}
			s.Close()
		})
	}
	wg.Go(func() {
		for range 200 {
			hub.Publish(live.Event{SessionID: session})
		}
	})
	wg.Wait()

	if n := hub.Subscribers(session); n != 0 {
		t.Errorf("subscribers = %d at the end, want 0", n)
	}
}

func TestListen(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx, cancel := context.WithCancel(context.Background())

	hub := live.NewHub(quiet, 4)
	done := make(chan error, 1)
	go func() { done <- hub.Listen(ctx, pool, "test_channel", "other_channel") }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Listen returned %v after cancel, want nil", err)
		}
	})

	session := uuid.New()
	sub := hub.Subscribe(session)
	defer sub.Close()

	// notifyUntilReceived repeats the NOTIFY because LISTEN may not be in
	// place yet when the test starts (or right after a reconnect).
	notifyUntilReceived := func(channel string, want live.Event) {
		t.Helper()
		payload, _ := json.Marshal(want)
		want.Channel = channel // not in the payload: set from where it arrived
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := pool.Exec(ctx, "SELECT pg_notify($1, $2)", channel, string(payload)); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-sub.C:
				if got != want {
					t.Fatalf("got %v, want %v", got, want)
				}
				return
			case <-time.After(100 * time.Millisecond):
			}
		}
		t.Fatal("notification never arrived")
	}

	t.Run("delivers notifications", func(t *testing.T) {
		notifyUntilReceived("test_channel", live.Event{SessionID: session, ShotID: uuid.New()})
	})

	t.Run("tells channels apart", func(t *testing.T) {
		notifyUntilReceived("other_channel", live.Event{SessionID: session})
	})

	t.Run("reconnects after the connection is killed", func(t *testing.T) {
		// Kill the listener's backend the way a DB failover or restart would.
		_, err := pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
			WHERE query LIKE 'LISTEN%' AND pid <> pg_backend_pid()`)
		if err != nil {
			t.Fatal(err)
		}
		notifyUntilReceived("test_channel", live.Event{SessionID: session, ShotID: uuid.New()})
	})
}
