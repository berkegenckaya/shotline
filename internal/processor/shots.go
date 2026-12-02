// Package processor consumes domain events and derives data from them.
package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/physics"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// ShotProcessedChannel is the Postgres NOTIFY channel live views listen on.
const ShotProcessedChannel = "shot_processed"

// ErrPermanent marks a message that can never succeed (malformed payload,
// impossible physics). Retrying is pointless; it goes to the dead-letter topic.
var ErrPermanent = errors.New("permanent failure")

// Shots computes flight metrics for every recorded shot.
type Shots struct {
	pool *pgxpool.Pool
	log  *slog.Logger
}

// NewShots returns a Shots consumer.
func NewShots(pool *pgxpool.Pool, log *slog.Logger) *Shots {
	return &Shots{pool: pool, log: log}
}

const shotsConsumer = "shot-metrics"

// Handle processes one ShotRecorded message. It is idempotent: the event id
// is recorded in the same transaction as the metrics, so a redelivered or
// republished event is acknowledged without doing the work twice.
func (s *Shots) Handle(ctx context.Context, data []byte) error {
	var evt events.ShotRecorded
	if err := json.Unmarshal(data, &evt); err != nil {
		return fmt.Errorf("%w: decode ShotRecorded: %w", ErrPermanent, err)
	}

	flight, err := physics.Simulate(physics.Launch{
		BallSpeedMps:       evt.BallSpeedMps,
		LaunchAngleDeg:     evt.LaunchAngleDeg,
		LaunchDirectionDeg: evt.LaunchDirectionDeg,
		SpinRpm:            evt.SpinRpm,
		SpinAxisDeg:        evt.SpinAxisDeg,
	})
	if err != nil {
		return fmt.Errorf("%w: simulate shot %s: %w", ErrPermanent, evt.ShotID, err)
	}

	var smash *float64
	if evt.ClubSpeedMps != nil && *evt.ClubSpeedMps > 0 {
		v := evt.BallSpeedMps / *evt.ClubSpeedMps
		smash = &v
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)

	fresh, err := q.MarkMessageProcessed(ctx, db.MarkMessageProcessedParams{
		Consumer: shotsConsumer, MessageID: evt.EventID.String(),
	})
	if err != nil {
		return fmt.Errorf("dedupe: %w", err)
	}
	if fresh == 0 {
		s.log.Debug("duplicate event skipped", "event_id", evt.EventID)
		return nil
	}

	if err := q.InsertShotMetrics(ctx, db.InsertShotMetricsParams{
		ShotID:       evt.ShotID,
		CarryM:       flight.CarryM,
		TotalM:       flight.TotalM,
		ApexM:        flight.ApexM,
		LateralM:     flight.LateralM,
		FlightTimeS:  flight.FlightTimeS,
		SmashFactor:  smash,
		ModelVersion: physics.ModelVersion,
	}); err != nil {
		return fmt.Errorf("insert metrics: %w", err)
	}
	if err := q.IncrementSessionShotCount(ctx, evt.SessionID); err != nil {
		return fmt.Errorf("session summary: %w", err)
	}

	payload, _ := json.Marshal(map[string]string{
		"session_id": evt.SessionID.String(), "shot_id": evt.ShotID.String(),
	})
	if err := q.Notify(ctx, db.NotifyParams{Channel: ShotProcessedChannel, Payload: string(payload)}); err != nil {
		return fmt.Errorf("notify: %w", err)
	}
	return tx.Commit(ctx)
}
