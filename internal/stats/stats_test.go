package stats_test

import (
	"context"
	"errors"
	"math"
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
	deviceID  uuid.UUID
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
	return &fixture{t: t, pool: pool, svc: stats.NewService(pool), athleteID: athlete.ID, deviceID: device.ID, sessionID: session.ID}
}

// nextSession starts another session for the same athlete; shots added
// from now on go to it.
func (f *fixture) nextSession() {
	f.t.Helper()
	session, err := db.New(f.pool).CreateSession(context.Background(),
		db.CreateSessionParams{AthleteID: f.athleteID, DeviceID: f.deviceID})
	if err != nil {
		f.t.Fatal(err)
	}
	f.sessionID = session.ID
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

// addProcessed records a shot together with the metrics the processor
// would have written, so aggregates can be checked against known numbers.
func (f *fixture) addProcessed(seq int32, club string, carry, lateral float64, clubSpeed *float64) {
	f.t.Helper()
	ctx := context.Background()
	q := db.New(f.pool)
	shot, err := q.InsertShot(ctx, db.InsertShotParams{
		SessionID: f.sessionID, AthleteID: f.athleteID, Seq: seq, Club: club,
		BallSpeedMps: 50 + float64(seq), ClubSpeedMps: clubSpeed,
		LaunchAngleDeg: 16, SpinRpm: 7000, CapturedAt: time.Now(),
	})
	if err != nil {
		f.t.Fatal(err)
	}
	var smash *float64
	if clubSpeed != nil {
		v := shot.BallSpeedMps / *clubSpeed
		smash = &v
	}
	err = q.InsertShotMetrics(ctx, db.InsertShotMetricsParams{
		ShotID: shot.ID, CarryM: carry, TotalM: carry + 5, ApexM: 25,
		LateralM: lateral, FlightTimeS: 6, SmashFactor: smash, ModelVersion: "test",
	})
	if err != nil {
		f.t.Fatal(err)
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

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestClubStats(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()
	speed := func(v float64) *float64 { return &v }

	f := newFixture(t, pool)
	// 7i: carries 100..140 and laterals -4..4, chosen so every expected
	// value below can be worked out by hand.
	for i, carry := range []float64{100, 110, 120, 130, 140} {
		f.addProcessed(int32(i+1), "7i", carry, float64(i*2-4), speed(40)) //nolint:gosec // tiny loop index
	}
	// driver: a single shot, without club speed.
	f.addProcessed(6, "driver", 230, 10, nil)
	// An unprocessed shot must not count anywhere.
	f.addShots(7)

	t.Run("aggregates per club, longest club first", func(t *testing.T) {
		clubs, err := f.svc.ClubStats(ctx, f.athleteID, stats.ClubFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 2 || clubs[0].Club != "driver" || clubs[1].Club != "7i" {
			t.Fatalf("clubs = %+v, want driver then 7i", clubs)
		}

		iron := clubs[1]
		if iron.Shots != 5 {
			t.Errorf("7i shots = %d, want 5 (the unprocessed shot is excluded)", iron.Shots)
		}
		// percentile_cont interpolates: p10 of 100..140 sits 40% of the
		// way from 100 to 110.
		want := stats.Distribution{Avg: 120, P10: 104, P50: 120, P90: 136, Best: 140}
		if got := iron.Carry; !near(got.Avg, want.Avg) || !near(got.P10, want.P10) ||
			!near(got.P50, want.P50) || !near(got.P90, want.P90) || !near(got.Best, want.Best) {
			t.Errorf("7i carry = %+v, want %+v", got, want)
		}
		// Sample stddev of -4,-2,0,2,4: sqrt((16+4+0+4+16)/4) = sqrt(10).
		if iron.LateralStddev == nil || !near(*iron.LateralStddev, math.Sqrt(10)) {
			t.Errorf("7i lateral stddev = %v, want sqrt(10)", iron.LateralStddev)
		}
		// Ball speeds 51..55 over a 40 m/s club speed.
		if iron.SmashAvg == nil || !near(*iron.SmashAvg, 53.0/40) {
			t.Errorf("7i smash = %v, want %v", iron.SmashAvg, 53.0/40)
		}
		if !near(iron.BallSpeed.Avg, 53) || !near(iron.BallSpeed.Best, 55) {
			t.Errorf("7i ball speed = %+v, want avg 53 best 55", iron.BallSpeed)
		}
	})

	t.Run("undefined values are null, not zero", func(t *testing.T) {
		clubs, err := f.svc.ClubStats(ctx, f.athleteID, stats.ClubFilter{Club: "driver"})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 1 {
			t.Fatalf("got %d clubs, want only driver", len(clubs))
		}
		if d := clubs[0]; d.LateralStddev != nil || d.SmashAvg != nil {
			t.Errorf("driver stddev = %v, smash = %v; want both nil (1 shot, no club speed)",
				d.LateralStddev, d.SmashAvg)
		}
	})

	t.Run("filters by session and capture time", func(t *testing.T) {
		first := f.sessionID
		f.nextSession()
		f.addProcessed(1, "7i", 160, 0, nil)

		clubs, err := f.svc.ClubStats(ctx, f.athleteID, stats.ClubFilter{Session: f.sessionID})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 1 || clubs[0].Club != "7i" || clubs[0].Shots != 1 || !near(clubs[0].Carry.Avg, 160) {
			t.Errorf("second session = %+v, want one 7i shot of 160", clubs)
		}
		clubs, err = f.svc.ClubStats(ctx, f.athleteID, stats.ClubFilter{Session: first, Club: "7i"})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 1 || clubs[0].Shots != 5 {
			t.Errorf("first session 7i = %+v, want its 5 shots only", clubs)
		}

		// Every fixture shot was captured just now.
		hour := time.Hour
		for _, tc := range []struct {
			name   string
			filter stats.ClubFilter
			clubs  int
		}{
			{"window around now", stats.ClubFilter{Since: time.Now().Add(-hour), Before: time.Now().Add(hour)}, 2},
			{"all before an hour ago", stats.ClubFilter{Before: time.Now().Add(-hour)}, 0},
			{"all from an hour ahead", stats.ClubFilter{Since: time.Now().Add(hour)}, 0},
		} {
			clubs, err := f.svc.ClubStats(ctx, f.athleteID, tc.filter)
			if err != nil {
				t.Fatal(err)
			}
			if len(clubs) != tc.clubs {
				t.Errorf("%s: %d clubs, want %d", tc.name, len(clubs), tc.clubs)
			}
		}
	})

	t.Run("athletes only see their own shots", func(t *testing.T) {
		other := newFixture(t, pool)
		clubs, err := other.svc.ClubStats(ctx, other.athleteID, stats.ClubFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 0 {
			t.Errorf("new athlete sees %d clubs, want 0", len(clubs))
		}
		// Naming someone else's session does not help either.
		clubs, err = other.svc.ClubStats(ctx, other.athleteID, stats.ClubFilter{Session: f.sessionID})
		if err != nil {
			t.Fatal(err)
		}
		if len(clubs) != 0 {
			t.Errorf("other athlete's session gives %d clubs, want 0", len(clubs))
		}
	})
}

func TestListSessions(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()

	f := newFixture(t, pool)
	first := f.sessionID
	f.addProcessed(1, "7i", 120, 0, nil)
	f.addProcessed(2, "driver", 230, 0, nil)
	f.addShots(3) // unprocessed still counts as a recorded shot
	f.nextSession()
	second := f.sessionID // no shots yet

	t.Run("newest first, with shots and clubs", func(t *testing.T) {
		got, err := f.svc.ListSessions(ctx, f.athleteID, stats.SessionFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].ID != second || got[1].ID != first {
			t.Fatalf("sessions = %+v, want second then first", got)
		}
		if got[0].Shots != 0 || len(got[0].Clubs) != 0 {
			t.Errorf("empty session = %+v, want no shots or clubs", got[0])
		}
		if got[1].Shots != 3 || !slices.Equal(got[1].Clubs, []string{"7i", "driver"}) {
			t.Errorf("first session = %+v, want 3 shots with 7i and driver", got[1])
		}
	})

	t.Run("limit and time window", func(t *testing.T) {
		got, err := f.svc.ListSessions(ctx, f.athleteID, stats.SessionFilter{Limit: 1})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != second {
			t.Errorf("limit 1 = %+v, want only the newest", got)
		}
		got, err = f.svc.ListSessions(ctx, f.athleteID, stats.SessionFilter{Since: time.Now().Add(time.Hour), Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Errorf("sessions from an hour ahead = %+v, want none", got)
		}
	})

	t.Run("athletes only see their own sessions", func(t *testing.T) {
		other := newFixture(t, pool)
		got, err := other.svc.ListSessions(ctx, other.athleteID, stats.SessionFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].ID != other.sessionID {
			t.Errorf("other athlete sees %+v, want only their own session", got)
		}
	})
}
