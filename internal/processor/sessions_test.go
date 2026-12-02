package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/processor"
)

// recorder wraps the fake coach: it counts calls, keeps the last input,
// and can be told to break the summary or fail outright.
type recorder struct {
	calls  int
	last   coach.Input
	err    error
	mangle func(*coach.Summary)
}

func (r *recorder) Summarize(ctx context.Context, in coach.Input) (coach.Result, error) {
	r.calls++
	r.last = in
	if r.err != nil {
		return coach.Result{Model: "fake"}, r.err
	}
	res, err := coach.Fake{}.Summarize(ctx, in)
	if r.mangle != nil {
		r.mangle(&res.Summary)
	}
	return res, err
}

type fixture struct {
	t       *testing.T
	pool    *pgxpool.Pool
	q       *db.Queries
	athlete uuid.UUID
	device  uuid.UUID
}

func newFixture(t *testing.T) *fixture {
	pool, _ := pgtest.New(t)
	q := db.New(pool)
	ctx := context.Background()
	a, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: "p", Handedness: "left"})
	if err != nil {
		t.Fatal(err)
	}
	d, err := q.CreateDevice(ctx, db.CreateDeviceParams{AthleteID: a.ID, Name: "d", ApiKeyHash: []byte(uuid.NewString())})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, pool: pool, q: q, athlete: a.ID, device: d.ID}
}

// session stores a session whose shots all have metrics: n shots per club,
// carries 100, 101, ... metres, landing alternately 2 m left and right.
func (f *fixture) session(clubs map[string]int) uuid.UUID {
	f.t.Helper()
	ctx := context.Background()
	s, err := f.q.CreateSession(ctx, db.CreateSessionParams{AthleteID: f.athlete, DeviceID: f.device})
	if err != nil {
		f.t.Fatal(err)
	}
	seq := int32(0)
	for club, n := range clubs {
		for i := range n {
			seq++
			shot, err := f.q.InsertShot(ctx, db.InsertShotParams{
				SessionID: s.ID, AthleteID: f.athlete, Seq: seq, Club: club,
				BallSpeedMps: 50, LaunchAngleDeg: 15, SpinRpm: 6000, CapturedAt: time.Now(),
			})
			if err != nil {
				f.t.Fatal(err)
			}
			lateral := 2.0
			if i%2 == 0 {
				lateral = -2
			}
			if err := f.q.InsertShotMetrics(ctx, db.InsertShotMetricsParams{
				ShotID: shot.ID, CarryM: 100 + float64(i), TotalM: 105, ApexM: 25,
				LateralM: lateral, FlightTimeS: 6, ModelVersion: "test",
			}); err != nil {
				f.t.Fatal(err)
			}
		}
	}
	return s.ID
}

func (f *fixture) closed(session uuid.UUID, shots int64) []byte {
	data, _ := json.Marshal(events.SessionClosed{
		EventID: uuid.New(), OccurredAt: time.Now(), SessionID: session, AthleteID: f.athlete, ShotCount: shots,
	})
	return data
}

func (f *fixture) summary(session uuid.UUID) db.SessionSummary {
	f.t.Helper()
	s, err := f.q.GetSessionSummary(context.Background(), session)
	if err != nil {
		f.t.Fatal(err)
	}
	return s
}

func TestSessionsHandle(t *testing.T) {
	ctx := context.Background()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("waits until every shot has its metrics", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{}
		id := f.session(map[string]int{"7i": 12})
		err := processor.NewSessions(f.pool, rec, log).Handle(ctx, f.closed(id, 13)) // one shot still in flight
		if !errors.Is(err, processor.ErrNotReady) || errors.Is(err, processor.ErrPermanent) {
			t.Fatalf("want a retryable ErrNotReady, got %v", err)
		}
		if rec.calls != 0 {
			t.Error("the coach must not be asked about an incomplete session")
		}
	})

	t.Run("stores a valid summary once and announces it", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{}
		sessions := processor.NewSessions(f.pool, rec, log)
		id := f.session(map[string]int{"7i": 6, "pw": 6})

		conn, err := f.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(ctx, "LISTEN "+events.SessionSummaryChannel); err != nil {
			t.Fatal(err)
		}

		msg := f.closed(id, 12)
		for range 3 { // redelivered
			if err := sessions.Handle(ctx, msg); err != nil {
				t.Fatal(err)
			}
		}
		if rec.calls != 1 {
			t.Errorf("coach called %d times, want 1", rec.calls)
		}

		s := f.summary(id)
		if s.Status != "ready" || s.ShotCount != 12 || *s.CoachModel != "fake" || *s.PromptVersion != coach.PromptVersion {
			t.Errorf("summary row = %+v", s)
		}
		var stored coach.Summary
		if err := json.Unmarshal(s.Coaching, &stored); err != nil {
			t.Fatal(err)
		}
		if err := stored.Validate(rec.last); err != nil {
			t.Errorf("stored summary is invalid: %v", err)
		}
		if rec.last.Handedness != "left" || len(rec.last.History) != 0 {
			t.Errorf("input = %+v, want left-handed, no history", rec.last)
		}

		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		n, err := conn.Conn().WaitForNotification(wctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(n.Payload, id.String()) {
			t.Errorf("notification payload = %s", n.Payload)
		}
	})

	t.Run("a short session is skipped without a model call", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{}
		id := f.session(map[string]int{"dr": coach.MinShots - 1})
		if err := processor.NewSessions(f.pool, rec, log).Handle(ctx, f.closed(id, coach.MinShots-1)); err != nil {
			t.Fatal(err)
		}
		// ShotCount proves the shots were found and counted, not missed.
		if s := f.summary(id); rec.calls != 0 || s.Status != "skipped" || s.Coaching != nil || s.ShotCount != coach.MinShots-1 {
			t.Errorf("calls %d, row %+v", rec.calls, s)
		}
	})

	t.Run("invalid output is not stored and the next attempt can succeed", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{mangle: func(s *coach.Summary) { s.Focus[0].Club = "lw" }} // never hit
		sessions := processor.NewSessions(f.pool, rec, log)
		id := f.session(map[string]int{"9i": 10})
		msg := f.closed(id, 10)

		err := sessions.Handle(ctx, msg)
		if !errors.Is(err, coach.ErrInvalid) || errors.Is(err, processor.ErrPermanent) {
			t.Fatalf("want a retryable ErrInvalid, got %v", err)
		}
		if _, err := f.q.GetSessionSummary(ctx, id); err == nil {
			t.Fatal("nothing may be stored for invalid output")
		}

		rec.mangle = nil
		if err := sessions.Handle(ctx, msg); err != nil {
			t.Fatal(err)
		}
		if s := f.summary(id); s.Status != "ready" {
			t.Errorf("status after retry = %s", s.Status)
		}
	})

	t.Run("a refusal is reported as permanent", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{err: coach.ErrRefused}
		id := f.session(map[string]int{"9i": 10})
		err := processor.NewSessions(f.pool, rec, log).Handle(ctx, f.closed(id, 10))
		if !errors.Is(err, processor.ErrPermanent) {
			t.Fatalf("want ErrPermanent, got %v", err)
		}
	})

	t.Run("history covers other sessions and only this session's clubs", func(t *testing.T) {
		f := newFixture(t)
		rec := &recorder{}
		f.session(map[string]int{"7i": 4, "dr": 4}) // earlier session
		id := f.session(map[string]int{"7i": 10})
		if err := processor.NewSessions(f.pool, rec, log).Handle(ctx, f.closed(id, 10)); err != nil {
			t.Fatal(err)
		}
		h := rec.last.History
		if len(h) != 1 || h[0].Club != "7i" || h[0].Shots != 4 {
			t.Errorf("history = %+v, want the earlier 4 shots with the 7 iron only", h)
		}
		if s := rec.last.Session; len(s) != 1 || s[0].Shots != 10 || s[0].LateralStdM == nil {
			t.Errorf("session = %+v", s)
		}
	})
}
