package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// ErrNotReady means the session closed before all of its shots were
// processed. Shots and the close event travel on different topics, so this
// is expected now and then; the message is simply retried later.
var ErrNotReady = errors.New("session metrics are not complete yet")

const sessionsConsumer = "session-coach"

// Sessions writes a coaching summary when a session closes.
type Sessions struct {
	pool    *pgxpool.Pool
	coach   coach.Coach
	log     *slog.Logger
	Timeout time.Duration // per model call
}

// NewSessions returns a Sessions consumer that asks c for summaries.
func NewSessions(pool *pgxpool.Pool, c coach.Coach, log *slog.Logger) *Sessions {
	return &Sessions{pool: pool, coach: c, log: log, Timeout: 90 * time.Second}
}

// Handle processes one SessionClosed message.
//
// The model call is slow and costs money, so it happens outside any
// transaction and only once the session is complete. The result is then
// stored in one transaction with the dedupe row, as the shots consumer
// does. Two deliveries racing each other could both call the model; only
// the first one to commit is stored. That rare double cost is accepted in
// exchange for holding no locks during the call.
func (s *Sessions) Handle(ctx context.Context, data []byte) error {
	var evt events.SessionClosed
	if err := json.Unmarshal(data, &evt); err != nil {
		return fmt.Errorf("%w: decode SessionClosed: %w", ErrPermanent, err)
	}
	q := db.New(s.pool)

	// Fast path for redeliveries: the summary is already there.
	switch sum, err := q.GetSessionSummary(ctx, evt.SessionID); {
	case err == nil && sum.Status != "pending":
		return nil
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return err
	}

	processed, err := q.CountSessionMetrics(ctx, evt.SessionID)
	if err != nil {
		return err
	}
	if int64(processed) < evt.ShotCount {
		return fmt.Errorf("%w: %d of %d shots", ErrNotReady, processed, evt.ShotCount)
	}

	in, err := s.input(ctx, q, evt)
	if err != nil {
		return err
	}
	if in.Shots() < coach.MinShots {
		s.log.Info("session too short for coaching", "session_id", evt.SessionID, "shots", in.Shots())
		return s.save(ctx, evt, in, "skipped", nil)
	}

	callCtx, cancel := context.WithTimeout(ctx, s.Timeout)
	res, err := s.coach.Summarize(callCtx, in)
	cancel()
	// Log usage even when the call failed: a failed call can still cost.
	s.log.Info("coach call",
		"session_id", evt.SessionID, "model", res.Model, "prompt_version", res.PromptVersion,
		"input_tokens", res.Usage.InputTokens, "output_tokens", res.Usage.OutputTokens,
		"cost_usd", res.Usage.CostUSD, "price_known", coach.PriceKnown(res.Model) || res.Model == "fake",
		"latency_ms", res.Usage.Latency.Milliseconds(), "ok", err == nil)
	switch {
	case errors.Is(err, coach.ErrRefused):
		return fmt.Errorf("%w: %w", ErrPermanent, err)
	case err != nil:
		return err // retried with backoff, then dead-lettered
	}
	if err := res.Summary.Validate(in); err != nil {
		return err // a new attempt may well produce valid output
	}
	return s.save(ctx, evt, in, "ready", &res)
}

// input loads this session's per-club numbers, and the same clubs from the
// athlete's other sessions for comparison.
func (s *Sessions) input(ctx context.Context, q *db.Queries, evt events.SessionClosed) (coach.Input, error) {
	athlete, err := q.GetAthlete(ctx, evt.AthleteID)
	if err != nil {
		return coach.Input{}, fmt.Errorf("load athlete: %w", err)
	}
	in := coach.Input{Handedness: athlete.Handedness}

	rows, err := q.ClubLines(ctx, db.ClubLinesParams{
		AthleteID: evt.AthleteID, SessionID: evt.SessionID, InSession: true,
	})
	if err != nil {
		return coach.Input{}, fmt.Errorf("session club lines: %w", err)
	}
	in.Session = clubLines(rows)
	if len(in.Session) == 0 {
		return in, nil
	}

	rows, err = q.ClubLines(ctx, db.ClubLinesParams{
		AthleteID: evt.AthleteID, SessionID: evt.SessionID, InSession: false, Clubs: in.Clubs(),
	})
	if err != nil {
		return coach.Input{}, fmt.Errorf("history club lines: %w", err)
	}
	in.History = clubLines(rows)
	return in, nil
}

// clubLines maps rows to coach lines. The query returns 0 for a spread or
// smash factor it could not compute; those become nil here, so the prompt
// says "n/a" rather than a misleading zero.
func clubLines(rows []db.ClubLinesRow) []coach.ClubLine {
	out := make([]coach.ClubLine, 0, len(rows))
	for _, r := range rows {
		l := coach.ClubLine{
			Club: r.Club, Shots: int(r.Shots),
			CarryAvgM: r.CarryAvg, CarryP10M: r.CarryP10, CarryP90M: r.CarryP90,
			LateralAvgM: r.LateralAvg, BallSpeedAvgMps: r.BallSpeedAvg,
		}
		if r.Shots > 1 {
			l.LateralStdM = &r.LateralStddev
		}
		if r.SmashShots > 0 {
			l.SmashAvg = &r.SmashAvg
		}
		out = append(out, l)
	}
	return out
}

func (s *Sessions) save(ctx context.Context, evt events.SessionClosed, in coach.Input, status string, res *coach.Result) error {
	p := db.SaveSessionCoachingParams{
		SessionID: evt.SessionID, ShotCount: int32(in.Shots()), Status: status, //nolint:gosec // a session holds far fewer than 2^31 shots
	}
	if res != nil {
		coaching, err := json.Marshal(res.Summary)
		if err != nil {
			return err
		}
		inTok := int32(res.Usage.InputTokens)              //nolint:gosec // token counts per call are far below 2^31
		outTok := int32(res.Usage.OutputTokens)            //nolint:gosec // as above
		latency := int32(res.Usage.Latency.Milliseconds()) //nolint:gosec // bounded by Timeout
		p.Coaching, p.CoachModel, p.PromptVersion = coaching, &res.Model, &res.PromptVersion
		p.InputTokens, p.OutputTokens, p.CostUsd, p.LatencyMs = &inTok, &outTok, &res.Usage.CostUSD, &latency
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	q := db.New(tx)

	fresh, err := q.MarkMessageProcessed(ctx, db.MarkMessageProcessedParams{
		Consumer: sessionsConsumer, MessageID: evt.EventID.String(),
	})
	if err != nil {
		return fmt.Errorf("dedupe: %w", err)
	}
	if fresh == 0 {
		return nil
	}
	if err := q.SaveSessionCoaching(ctx, p); err != nil {
		return fmt.Errorf("save coaching: %w", err)
	}
	payload, _ := json.Marshal(map[string]any{"session_id": evt.SessionID})
	if err := q.Notify(ctx, db.NotifyParams{Channel: events.SessionSummaryChannel, Payload: string(payload)}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
