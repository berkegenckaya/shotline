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
	if err := s.CheckSession(ctx, athleteID, sessionID); err != nil {
		return ShotPage{}, err
	}
	return s.ListSessionShots(ctx, sessionID, cursor, limit)
}

// CheckSession returns ErrSessionNotFound unless sessionID exists and
// belongs to athleteID.
func (s *Service) CheckSession(ctx context.Context, athleteID, sessionID uuid.UUID) error {
	_, err := db.New(s.pool).GetSessionForAthlete(ctx, db.GetSessionForAthleteParams{ID: sessionID, AthleteID: athleteID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSessionNotFound
	}
	if err != nil {
		return fmt.Errorf("get session: %w", err)
	}
	return nil
}

// ListSessionShots is ListShots without the ownership check, for callers
// that have authorized access to the session another way (a watch token).
func (s *Service) ListSessionShots(ctx context.Context, sessionID uuid.UUID, cursor string, limit int) (ShotPage, error) {
	afterSeq, err := decodeCursor(cursor)
	if err != nil {
		return ShotPage{}, err
	}
	limit = min(max(limit, 1), MaxPageSize)

	// Ask for one extra row: if it comes back there is a next page, and we
	// know it without a separate COUNT query.
	rows, err := db.New(s.pool).ListSessionShots(ctx, db.ListSessionShotsParams{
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

// ErrShotNotFound is returned by SessionShot.
var ErrShotNotFound = errors.New("shot not found")

// SessionShot returns one shot of a session with its metrics.
func (s *Service) SessionShot(ctx context.Context, sessionID, shotID uuid.UUID) (Shot, error) {
	r, err := db.New(s.pool).GetSessionShot(ctx, db.GetSessionShotParams{ShotID: shotID, SessionID: sessionID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Shot{}, ErrShotNotFound
	}
	if err != nil {
		return Shot{}, fmt.Errorf("get shot: %w", err)
	}
	// Same columns as a list row; converting lets both share shotFromRow.
	return shotFromRow(db.ListSessionShotsRow(r)), nil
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

// ClubStats summarises an athlete's processed shots with one club.
// Distances are metres and speeds m/s, like the rest of the API.
type ClubStats struct {
	Club  string `json:"club"`
	Shots int32  `json:"shots"`
	// Carry shows the spread as well as the average: p10..p90 is the
	// window 8 of 10 shots land in, which is what club selection needs.
	Carry      Distribution `json:"carry_m"`
	TotalAvg   float64      `json:"total_avg_m"`
	ApexAvg    float64      `json:"apex_avg_m"`
	LateralAvg float64      `json:"lateral_avg_m"`
	// LateralStddev is null with fewer than two shots: spread is undefined.
	LateralStddev *float64     `json:"lateral_stddev_m"`
	BallSpeed     SpeedSummary `json:"ball_speed_mps"`
	// SmashAvg is null when no shot with this club had a club speed.
	SmashAvg *float64 `json:"smash_avg"`
}

// Distribution is the shape of one metric across shots.
type Distribution struct {
	Avg  float64 `json:"avg"`
	P10  float64 `json:"p10"`
	P50  float64 `json:"p50"`
	P90  float64 `json:"p90"`
	Best float64 `json:"best"` // personal record
}

// SpeedSummary is the average and fastest of a speed.
type SpeedSummary struct {
	Avg  float64 `json:"avg"`
	Best float64 `json:"best"`
}

// ClubFilter narrows ClubStats. The zero value means all of the athlete's
// shots.
type ClubFilter struct {
	Club    string    // one club; "" for all
	Session uuid.UUID // one session; uuid.Nil for all
	Since   time.Time // shots captured at or after; zero for no lower bound
	Before  time.Time // shots captured before; zero for no upper bound
}

// ClubStats returns per-club stats for athleteID, longest club first.
// Shots the processor has not handled yet are not counted. A session that
// is not the athlete's simply matches no shots.
func (s *Service) ClubStats(ctx context.Context, athleteID uuid.UUID, f ClubFilter) ([]ClubStats, error) {
	params := db.AthleteClubStatsParams{AthleteID: athleteID}
	if f.Club != "" {
		params.Club = &f.Club
	}
	if f.Session != uuid.Nil {
		params.SessionID = uuid.NullUUID{UUID: f.Session, Valid: true}
	}
	if !f.Since.IsZero() {
		params.Since = &f.Since
	}
	if !f.Before.IsZero() {
		params.Before = &f.Before
	}
	rows, err := db.New(s.pool).AthleteClubStats(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("club stats: %w", err)
	}

	out := make([]ClubStats, 0, len(rows))
	for _, r := range rows {
		cs := ClubStats{
			Club:  r.Club,
			Shots: r.Shots,
			Carry: Distribution{
				Avg: r.CarryAvg, P10: r.CarryP10, P50: r.CarryP50, P90: r.CarryP90, Best: r.CarryBest,
			},
			TotalAvg:   r.TotalAvg,
			ApexAvg:    r.ApexAvg,
			LateralAvg: r.LateralAvg,
			BallSpeed:  SpeedSummary{Avg: r.BallSpeedAvg, Best: r.BallSpeedBest},
		}
		// The query returns 0 for undefined values (sqlc cannot type a
		// nullable aggregate); the counts tell us which zeros are real.
		if r.Shots > 1 {
			cs.LateralStddev = &r.LateralStddev
		}
		if r.SmashShots > 0 {
			cs.SmashAvg = &r.SmashAvg
		}
		out = append(out, cs)
	}
	return out, nil
}

// SessionInfo is one of an athlete's sessions at a glance.
type SessionInfo struct {
	ID        uuid.UUID  `json:"id"`
	Status    string     `json:"status"` // "open" or "closed"
	StartedAt time.Time  `json:"started_at"`
	ClosedAt  *time.Time `json:"closed_at"`
	Shots     int32      `json:"shots"` // recorded, processed or not
	Clubs     []string   `json:"clubs"`
}

// SessionFilter narrows ListSessions to sessions started in [Since, Before);
// a zero time leaves that end open. Limit is clamped to 1..MaxPageSize.
type SessionFilter struct {
	Since  time.Time
	Before time.Time
	Limit  int
}

// ListSessions returns athleteID's sessions, newest first.
func (s *Service) ListSessions(ctx context.Context, athleteID uuid.UUID, f SessionFilter) ([]SessionInfo, error) {
	params := db.ListAthleteSessionsParams{
		AthleteID: athleteID,
		PageSize:  int32(min(max(f.Limit, 1), MaxPageSize)), //nolint:gosec // clamped above
	}
	if !f.Since.IsZero() {
		params.Since = &f.Since
	}
	if !f.Before.IsZero() {
		params.Before = &f.Before
	}
	rows, err := db.New(s.pool).ListAthleteSessions(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	out := make([]SessionInfo, 0, len(rows))
	for _, r := range rows {
		out = append(out, SessionInfo(r))
	}
	return out, nil
}
