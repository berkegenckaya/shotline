// Package live fans processed-shot notifications out to clients watching
// a session in real time.
//
// One Postgres connection LISTENs for the processor's NOTIFYs; the Hub
// hands each one to the subscribers of that session. A slow subscriber is
// disconnected instead of being waited for, so it can never hold up the
// others: its client reconnects and catches up from the database.
package live

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Event says something about a session changed. SessionID and ShotID come
// from the NOTIFY payload the processor sends; Channel is the channel it
// arrived on, which tells a processed shot from a stored summary.
type Event struct {
	SessionID uuid.UUID `json:"session_id"`
	ShotID    uuid.UUID `json:"shot_id"` // zero for a summary
	Channel   string    `json:"-"`
}

// DefaultBuffer is how many events a subscriber may fall behind before
// it is dropped. A launch monitor records a shot every few seconds, so a
// healthy client is never more than one or two behind.
const DefaultBuffer = 16

// Hub routes events to per-session subscribers. It is safe for concurrent use.
type Hub struct {
	log    *slog.Logger
	buffer int

	mu   sync.Mutex
	subs map[uuid.UUID]map[*Subscription]struct{} // session -> set of subscribers
}

// NewHub returns a Hub whose subscribers buffer up to buffer events.
func NewHub(log *slog.Logger, buffer int) *Hub {
	return &Hub{log: log, buffer: buffer, subs: map[uuid.UUID]map[*Subscription]struct{}{}}
}

// Subscription receives the events of one session.
type Subscription struct {
	// C delivers events. It is closed when the subscription ends, either
	// by Close or because the subscriber fell too far behind.
	C <-chan Event

	c       chan Event
	hub     *Hub
	session uuid.UUID
}

// Subscribe starts receiving events for session. Call Close when done.
func (h *Hub) Subscribe(session uuid.UUID) *Subscription {
	c := make(chan Event, h.buffer)
	s := &Subscription{C: c, c: c, hub: h, session: session}

	h.mu.Lock()
	defer h.mu.Unlock()
	if h.subs[session] == nil {
		h.subs[session] = map[*Subscription]struct{}{}
	}
	h.subs[session][s] = struct{}{}
	return s
}

// Close ends the subscription. It is safe to call more than once and
// after the hub has already dropped the subscriber.
func (s *Subscription) Close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	s.hub.removeLocked(s)
}

// removeLocked unregisters s and closes its channel. Closing only when s
// is still registered, and only under the lock, guarantees a channel is
// closed exactly once and never sent to after closing.
func (h *Hub) removeLocked(s *Subscription) {
	set := h.subs[s.session]
	if _, ok := set[s]; !ok {
		return
	}
	delete(set, s)
	if len(set) == 0 {
		delete(h.subs, s.session) // don't leak an empty set per finished session
	}
	close(s.c)
}

// Publish delivers ev to every subscriber of its session without blocking:
// a subscriber whose buffer is full is dropped rather than waited for.
func (h *Hub) Publish(ev Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.subs[ev.SessionID] {
		select {
		case s.c <- ev:
		default:
			h.log.Warn("live subscriber too slow, dropping", "session_id", ev.SessionID)
			h.removeLocked(s) // deleting from a map while ranging over it is allowed in Go
		}
	}
}

// Subscribers returns how many subscribers are watching session.
func (h *Hub) Subscribers(session uuid.UUID) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.subs[session])
}

// Listen LISTENs on Postgres channels and publishes every notification
// until ctx is cancelled, reconnecting with backoff if the connection drops.
// Notifications sent while disconnected are lost; clients cover the gap by
// reading from the database when they (re)connect.
func (h *Hub) Listen(ctx context.Context, pool *pgxpool.Pool, channels ...string) error {
	const maxBackoff = 30 * time.Second
	backoff := time.Second
	for {
		listened, err := h.listenOnce(ctx, pool, channels)
		if ctx.Err() != nil {
			return nil
		}
		if listened {
			backoff = time.Second // it worked for a while: start over
		}
		h.log.Warn("live listener disconnected, retrying", "err", err, "in", backoff)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

// listenOnce runs one LISTEN connection until it fails. listened reports
// whether LISTEN itself succeeded.
func (h *Hub) listenOnce(ctx context.Context, pool *pgxpool.Pool, channels []string) (listened bool, err error) {
	pc, err := pool.Acquire(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire: %w", err)
	}
	// Take the connection out of the pool for good: it is about to hold
	// LISTEN state, which must not leak to whoever borrows it next.
	conn := pc.Hijack()
	defer func() { _ = conn.Close(context.Background()) }()

	// One connection can LISTEN on any number of channels.
	for _, ch := range channels {
		if _, err := conn.Exec(ctx, "LISTEN "+pgx.Identifier{ch}.Sanitize()); err != nil {
			return false, fmt.Errorf("listen %s: %w", ch, err)
		}
	}
	h.log.Info("live listener connected", "channels", channels)

	for {
		n, err := conn.WaitForNotification(ctx)
		if err != nil {
			return true, err
		}
		var ev Event
		if err := json.Unmarshal([]byte(n.Payload), &ev); err != nil {
			h.log.Warn("bad live notification", "payload", n.Payload, "err", err)
			continue
		}
		ev.Channel = n.Channel
		h.Publish(ev)
	}
}
