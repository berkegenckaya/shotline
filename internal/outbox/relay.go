// Package outbox moves events from the outbox table to Pub/Sub.
//
// Guarantees:
//   - At least once: a row is marked published only after Pub/Sub accepted
//     it. If the process dies between the two, the event is published again,
//     so consumers deduplicate by event_id.
//   - Per-key order: if publishing an event fails, later events with the
//     same ordering key (session) are held back until it succeeds.
//   - Horizontal scaling: batches are claimed with FOR UPDATE SKIP LOCKED,
//     so several relays never publish the same row concurrently.
package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"

	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// tracer is looked up on each use rather than kept in a variable: a
// tracer taken from the global provider stays tied to the first provider
// ever installed, so tests that install their own would miss spans.
func tracer() trace.Tracer {
	return otel.Tracer("github.com/berkegenckaya/shotline/internal/outbox")
}

// Publisher sends one message. *pubsub.Publisher implements it; tests use fakes.
type Publisher interface {
	Publish(ctx context.Context, topic, orderingKey string, data []byte, attrs map[string]string) error
}

// Relay polls the outbox and publishes pending events.
type Relay struct {
	pool *pgxpool.Pool
	pub  Publisher
	log  *slog.Logger

	BatchSize      int
	PollInterval   time.Duration
	PublishTimeout time.Duration
	Retention      time.Duration // published rows older than this are deleted
}

// New returns a Relay with production defaults.
func New(pool *pgxpool.Pool, pub Publisher, log *slog.Logger) *Relay {
	return &Relay{
		pool:           pool,
		pub:            pub,
		log:            log,
		BatchSize:      100,
		PollInterval:   200 * time.Millisecond,
		PublishTimeout: 10 * time.Second,
		Retention:      7 * 24 * time.Hour,
	}
}

// Run publishes until ctx is cancelled. Errors are logged and retried on
// the next tick; a database blip must not stop the relay for good.
func (r *Relay) Run(ctx context.Context) error {
	poll := time.NewTicker(r.PollInterval)
	defer poll.Stop()
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-cleanup.C:
			r.cleanup(ctx)
		case <-poll.C:
			// Drain: keep going while full batches come back.
			for {
				n, err := r.PublishBatch(ctx)
				if err != nil {
					if ctx.Err() == nil {
						r.log.Error("outbox relay batch failed", "err", err)
					}
					break
				}
				if n < r.BatchSize {
					break
				}
			}
		}
	}
}

// PublishBatch claims up to BatchSize pending rows, publishes them and
// returns how many were claimed.
func (r *Relay) PublishBatch(ctx context.Context) (int, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)

	rows, err := q.ClaimOutboxBatch(ctx, int32(r.BatchSize)) //nolint:gosec // small config value
	if err != nil {
		return 0, fmt.Errorf("claim batch: %w", err)
	}

	if len(rows) == 0 {
		return 0, nil // an idle poll; tracing it would be noise every 200ms
	}

	attrsOf := make([]map[string]string, len(rows))
	links := make([]trace.Link, 0, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row.Attributes, &attrsOf[i]); err != nil {
			attrsOf[i] = nil
		}
		// Each row carries the trace of the request that wrote it. One
		// batch serves many requests, so the batch span links to them
		// instead of joining any one of them as a child.
		rowCtx := otel.GetTextMapPropagator().Extract(ctx, propagation.MapCarrier(attrsOf[i]))
		if sc := trace.SpanContextFromContext(rowCtx); sc.IsValid() {
			links = append(links, trace.Link{SpanContext: sc})
		}
	}
	ctx, span := tracer().Start(ctx, "outbox publish",
		trace.WithSpanKind(trace.SpanKindProducer),
		trace.WithLinks(links...),
		trace.WithAttributes(attribute.Int("outbox.batch_size", len(rows))))
	defer span.End()

	var published []int64
	blocked := map[string]bool{} // ordering keys with a failed event in this batch

	for i, row := range rows {
		if row.OrderingKey != "" && blocked[row.OrderingKey] {
			continue // keep order: don't let a later event overtake a failed one
		}
		attrs := attrsOf[i]

		pubCtx, cancel := context.WithTimeout(ctx, r.PublishTimeout)
		err := r.pub.Publish(pubCtx, row.Topic, row.OrderingKey, row.Payload, attrs)
		cancel()

		if err != nil {
			blocked[row.OrderingKey] = true
			msg := err.Error()
			if mErr := q.MarkOutboxFailed(ctx, db.MarkOutboxFailedParams{ID: row.ID, LastError: &msg}); mErr != nil {
				return 0, fmt.Errorf("mark failed: %w", mErr)
			}
			span.RecordError(err, trace.WithAttributes(attribute.Int64("outbox.id", row.ID)))
			r.log.WarnContext(ctx, "outbox publish failed", "outbox_id", row.ID, "topic", row.Topic, "err", err)
			continue
		}
		published = append(published, row.ID)
	}

	if len(published) > 0 {
		if err := q.MarkOutboxPublished(ctx, published); err != nil {
			return 0, fmt.Errorf("mark published: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	span.SetAttributes(attribute.Int("outbox.published", len(published)))
	if len(published) > 0 {
		r.log.DebugContext(ctx, "outbox batch published", "count", len(published))
	}
	return len(rows), nil
}

func (r *Relay) cleanup(ctx context.Context) {
	n, err := db.New(r.pool).DeletePublishedOutbox(ctx, time.Now().Add(-r.Retention))
	if err != nil {
		r.log.Error("outbox cleanup failed", "err", err)
		return
	}
	if n > 0 {
		r.log.Info("outbox cleanup", "deleted", n)
	}
}
