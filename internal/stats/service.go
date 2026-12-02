// Package stats is the read side: what athletes and coaches query after
// shots have been recorded and processed.
package stats

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// Errors the handlers translate to HTTP status codes.
var (
	ErrSessionNotFound = errors.New("session not found")
	ErrBadCursor       = errors.New("invalid cursor")
)

// Page size limits for list endpoints.
const (
	DefaultPageSize = 50
	MaxPageSize     = 200
)

// Service answers read queries.
type Service struct {
	pool *pgxpool.Pool
}

// NewService returns a Service backed by pool.
func NewService(pool *pgxpool.Pool) *Service {
	return &Service{pool: pool}
}

// Shot is a recorded shot with its derived metrics, if computed yet.
type Shot struct {
	ID                 uuid.UUID `json:"id"`
	Seq                int32     `json:"seq"`
	Club               string    `json:"club"`
	BallSpeedMps       float64   `json:"ball_speed_mps"`
	ClubSpeedMps       *float64  `json:"club_speed_mps"`
	LaunchAngleDeg     float64   `json:"launch_angle_deg"`
	LaunchDirectionDeg float64   `json:"launch_direction_deg"`
	SpinRpm            float64   `json:"spin_rpm"`
	SpinAxisDeg        float64   `json:"spin_axis_deg"`
	CapturedAt         time.Time `json:"captured_at"`
	// Metrics is null while the processor has not handled the shot yet:
	// the read side is eventually consistent with the write side.
	Metrics *Metrics `json:"metrics"`
}

// Metrics are values the flight model derived from a shot.
type Metrics struct {
	CarryM      float64  `json:"carry_m"`
	TotalM      float64  `json:"total_m"`
	ApexM       float64  `json:"apex_m"`
	LateralM    float64  `json:"lateral_m"`
	FlightTimeS float64  `json:"flight_time_s"`
	SmashFactor *float64 `json:"smash_factor"`
}

// ShotPage is one page of a session's shots. NextCursor is empty on the last page.
type ShotPage struct {
	Shots      []Shot `json:"shots"`
	NextCursor string `json:"next_cursor,omitempty"`
}

// ListShots returns up to limit shots of a session owned by athleteID, in
// seq order, starting after cursor ("" for the first page).
func (s *Service) ListShots(ctx context.Context, athleteID, sessionID uuid.UUID, cursor string, limit int) (ShotPage, error) {
	afterSeq, err := decodeCursor(cursor)
	if err != nil {
		return ShotPage{}, err
	}
	limit = min(max(limit, 1), MaxPageSize)

	q := db.New(s.pool)
	if _, err := q.GetSessionForAthlete(ctx, db.GetSessionForAthleteParams{ID: sessionID, AthleteID: athleteID}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ShotPage{}, ErrSessionNotFound
		}
		return ShotPage{}, fmt.Errorf("get session: %w", err)
	}

	// Ask for one extra row: if it comes back there is a next page, and we
	// know it without a separate COUNT query.
	rows, err := q.ListSessionShots(ctx, db.ListSessionShotsParams{
		SessionID: sessionID,
		AfterSeq:  afterSeq,
		PageSize:  int32(limit + 1), //nolint:gosec // bounded by MaxPageSize above
	})
	if err != nil {
		return ShotPage{}, fmt.Errorf("list shots: %w", err)
	}

	page := ShotPage{Shots: make([]Shot, 0, min(len(rows), limit))}
	for i, r := range rows {
		if i == limit {
			page.NextCursor = encodeCursor(page.Shots[limit-1].Seq)
			break
		}
		page.Shots = append(page.Shots, shotFromRow(r))
	}
	return page, nil
}

func shotFromRow(r db.ListSessionShotsRow) Shot {
	shot := Shot{
		ID: r.ID, Seq: r.Seq, Club: r.Club,
		BallSpeedMps: r.BallSpeedMps, ClubSpeedMps: r.ClubSpeedMps,
		LaunchAngleDeg: r.LaunchAngleDeg, LaunchDirectionDeg: r.LaunchDirectionDeg,
		SpinRpm: r.SpinRpm, SpinAxisDeg: r.SpinAxisDeg, CapturedAt: r.CapturedAt,
	}
	// carry_m is NOT NULL in shot_metrics, so NULL here means "no metrics row".
	if r.CarryM != nil {
		shot.Metrics = &Metrics{
			CarryM: *r.CarryM, TotalM: *r.TotalM, ApexM: *r.ApexM,
			LateralM: *r.LateralM, FlightTimeS: *r.FlightTimeS, SmashFactor: r.SmashFactor,
		}
	}
	return shot
}

// Cursors are opaque to clients (base64 of the last seq seen) so the
// pagination key can change later without breaking anyone.
func encodeCursor(seq int32) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.Itoa(int(seq))))
}

func decodeCursor(c string) (int32, error) {
	if c == "" {
		return 0, nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, ErrBadCursor
	}
	n, err := strconv.ParseInt(string(b), 10, 32)
	if err != nil || n < 0 {
		return 0, ErrBadCursor
	}
	return int32(n), nil
}
