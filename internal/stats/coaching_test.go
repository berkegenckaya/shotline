package stats_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

func TestCoaching(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()
	f := newFixture(t, pool)
	q := db.New(pool)

	t.Run("pending before the session is coached", func(t *testing.T) {
		c, err := f.svc.Coaching(ctx, f.athleteID, f.sessionID)
		if err != nil || c.Status != "pending" || c.Summary != nil {
			t.Fatalf("got %+v, %v", c, err)
		}
	})

	t.Run("ready with the stored summary and its origin", func(t *testing.T) {
		want := coach.Summary{
			Headline:  "Good session.",
			Strengths: []coach.Note{{Club: "7i", Note: "Straight."}},
			Focus:     []coach.Drill{{Club: "dr", Issue: "Wide.", Drill: "Gate drill."}},
		}
		data, _ := json.Marshal(want)
		model, version := "claude-opus-5-5", coach.PromptVersion
		if err := q.SaveSessionCoaching(ctx, db.SaveSessionCoachingParams{
			SessionID: f.sessionID, ShotCount: 12, Status: "ready", Coaching: data,
			CoachModel: &model, PromptVersion: &version,
		}); err != nil {
			t.Fatal(err)
		}
		c, err := f.svc.Coaching(ctx, f.athleteID, f.sessionID)
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != "ready" || c.Summary.Headline != want.Headline || c.Summary.Focus[0].Club != "dr" ||
			*c.Model != model || *c.PromptVersion != version {
			t.Errorf("got %+v", c)
		}
	})

	t.Run("another athlete's session is not found", func(t *testing.T) {
		_, err := f.svc.Coaching(ctx, uuid.New(), f.sessionID)
		if !errors.Is(err, stats.ErrSessionNotFound) {
			t.Fatalf("got %v", err)
		}
	})
}
