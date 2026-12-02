package stats_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// fixture is one athlete with one session in a real database.
type fixture struct {
	t         *testing.T
	pool      *pgxpool.Pool
	svc       *stats.Service
	athleteID uuid.UUID
	sessionID uuid.UUID
}

func newFixture(t *testing.T, pool *pgxpool.Pool) *fixture {
	t.Helper()
	ctx := context.Background()
	q := db.New(pool)

	athlete, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: "Test Golfer", Handedness: "right"})
	if err != nil {
		t.Fatal(err)
	}
	// The key hash only has to be unique; this test never authenticates.
	device, err := q.CreateDevice(ctx, db.CreateDeviceParams{
		AthleteID: athlete.ID, Name: "bay", ApiKeyHash: []byte(uuid.NewString()),
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := q.CreateSession(ctx, db.CreateSessionParams{AthleteID: athlete.ID, DeviceID: device.ID})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{t: t, pool: pool, svc: stats.NewService(pool), athleteID: athlete.ID, sessionID: session.ID}
}

func (f *fixture) addShots(seqs ...int32) {
	f.t.Helper()
	q := db.New(f.pool)
	for _, seq := range seqs {
		_, err := q.InsertShot(context.Background(), db.InsertShotParams{
			SessionID: f.sessionID, AthleteID: f.athleteID, Seq: seq, Club: "7i",
			BallSpeedMps: 53.6, LaunchAngleDeg: 16.3, SpinRpm: 7097, CapturedAt: time.Now(),
		})
		if err != nil {
			f.t.Fatal(err)
		}
	}
}

// pageAll follows NextCursor until the last page and returns every seq seen.
// between runs after each page, to simulate shots arriving mid-pagination.
func (f *fixture) pageAll(limit int, between func(page int)) []int32 {
	f.t.Helper()
	var seqs []int32
	cursor := ""
	for page := 1; ; page++ {
		if page > 100 {
			f.t.Fatal("pagination did not terminate")
		}
		got, err := f.svc.ListShots(context.Background(), f.athleteID, f.sessionID, cursor, limit)
		if err != nil {
			f.t.Fatal(err)
		}
		if len(got.Shots) > limit {
			f.t.Fatalf("page %d has %d shots, limit is %d", page, len(got.Shots), limit)
		}
		for _, s := range got.Shots {
			seqs = append(seqs, s.Seq)
		}
		if got.NextCursor == "" {
			return seqs
		}
		if between != nil {
			between(page)
		}
		cursor = got.NextCursor
	}
}

func TestListShots(t *testing.T) {
	// One container for all subtests: starting Postgres is the slow part.
	// Each subtest gets its own athlete and session, so they cannot interfere.
	pool, _ := pgtest.New(t)
	ctx := context.Background()

	t.Run("pages through every shot once, in order", func(t *testing.T) {
		f := newFixture(t, pool)
		f.addShots(1, 2, 3, 4, 5)

		got := f.pageAll(2, nil)

		if want := []int32{1, 2, 3, 4, 5}; !slices.Equal(got, want) {
			t.Fatalf("seqs = %v, want %v", got, want)
		}
	})

	t.Run("exact multiple of the page size has no empty last page", func(t *testing.T) {
		f := newFixture(t, pool)
		f.addShots(1, 2, 3, 4)

		page, err := f.svc.ListShots(ctx, f.athleteID, f.sessionID, "", 4)
		if err != nil {
			t.Fatal(err)
		}
		// The limit+1 probe found no 5th row, so the client is not sent
		// to fetch a page that would come back empty.
		if len(page.Shots) != 4 || page.NextCursor != "" {
			t.Fatalf("got %d shots, cursor %q; want 4 shots and no cursor", len(page.Shots), page.NextCursor)
		}
	})

	t.Run("shots arriving mid-pagination are neither skipped nor repeated", func(t *testing.T) {
		// This is what breaks OFFSET pagination during a live session.
		f := newFixture(t, pool)
		f.addShots(1, 2, 3, 4)

		got := f.pageAll(2, func(page int) {
			if page == 1 {
				f.addShots(5, 6)
			}
		})

		if want := []int32{1, 2, 3, 4, 5, 6}; !slices.Equal(got, want) {
			t.Fatalf("seqs = %v, want %v", got, want)
		}
	})

	t.Run("metrics are null until the processor has run", func(t *testing.T) {
		f := newFixture(t, pool)
		f.addShots(1, 2)
		page, err := f.svc.ListShots(ctx, f.athleteID, f.sessionID, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		err = db.New(pool).InsertShotMetrics(ctx, db.InsertShotMetricsParams{
			ShotID: page.Shots[0].ID, CarryM: 150, TotalM: 155, ApexM: 27,
			LateralM: -3, FlightTimeS: 6, ModelVersion: "test",
		})
		if err != nil {
			t.Fatal(err)
		}

		page, err = f.svc.ListShots(ctx, f.athleteID, f.sessionID, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		if m := page.Shots[0].Metrics; m == nil || m.CarryM != 150 {
			t.Errorf("shot 1 metrics = %+v, want carry 150", m)
		}
		if m := page.Shots[1].Metrics; m != nil {
			t.Errorf("shot 2 metrics = %+v, want nil (not processed yet)", m)
		}
	})

	t.Run("another athlete's session is not found", func(t *testing.T) {
		f := newFixture(t, pool)
		other := newFixture(t, pool)

		_, err := f.svc.ListShots(ctx, other.athleteID, f.sessionID, "", 10)

		if !errors.Is(err, stats.ErrSessionNotFound) {
			t.Fatalf("err = %v, want ErrSessionNotFound", err)
		}
	})

	t.Run("malformed cursors are rejected", func(t *testing.T) {
		f := newFixture(t, pool)
		// Table-driven test: the idiomatic Go way to run one check on many inputs.
		for _, cursor := range []string{"not base64!", "YWJj" /* "abc" */, "LTE" /* "-1" */} {
			_, err := f.svc.ListShots(ctx, f.athleteID, f.sessionID, cursor, 10)
			if !errors.Is(err, stats.ErrBadCursor) {
				t.Errorf("cursor %q: err = %v, want ErrBadCursor", cursor, err)
			}
		}
	})
}
