package stats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// Coaching is a session's coaching summary as the API returns it.
type Coaching struct {
	// Status is "pending" until the session is closed and coached, then
	// "ready", or "skipped" when the session was too short.
	Status        string         `json:"status"`
	Summary       *coach.Summary `json:"summary,omitempty"`
	Model         *string        `json:"model,omitempty"`
	PromptVersion *string        `json:"prompt_version,omitempty"`
}

// Coaching returns the summary of one of the athlete's sessions.
func (s *Service) Coaching(ctx context.Context, athleteID, sessionID uuid.UUID) (Coaching, error) {
	if err := s.CheckSession(ctx, athleteID, sessionID); err != nil {
		return Coaching{}, err
	}
	return s.SessionCoaching(ctx, sessionID)
}

// SessionCoaching is Coaching without the ownership check, for callers that
// have authorized access to the session another way (a watch token).
func (s *Service) SessionCoaching(ctx context.Context, sessionID uuid.UUID) (Coaching, error) {
	row, err := db.New(s.pool).GetSessionSummary(ctx, sessionID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Coaching{Status: "pending"}, nil
	}
	if err != nil {
		return Coaching{}, fmt.Errorf("get summary: %w", err)
	}
	c := Coaching{Status: row.Status, Model: row.CoachModel, PromptVersion: row.PromptVersion}
	if row.Coaching != nil {
		c.Summary = new(coach.Summary)
		if err := json.Unmarshal(row.Coaching, c.Summary); err != nil {
			return Coaching{}, fmt.Errorf("decode summary: %w", err)
		}
	}
	return c, nil
}
