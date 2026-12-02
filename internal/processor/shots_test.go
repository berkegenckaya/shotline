package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/processor"
)

func TestShotsHandle(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()
	q := db.New(pool)
	shots := processor.NewShots(pool, slog.New(slog.NewTextHandler(io.Discard, nil)))

	// Arrange: a real shot row, as ingest-api would have written it.
	athlete, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: "p", Handedness: "right"})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := q.CreateDevice(ctx, db.CreateDeviceParams{AthleteID: athlete.ID, Name: "d", ApiKeyHash: []byte("h")})
	if err != nil {
		t.Fatal(err)
	}
	sess, err := q.CreateSession(ctx, db.CreateSessionParams{AthleteID: athlete.ID, DeviceID: dev.ID})
	if err != nil {
		t.Fatal(err)
	}
	clubSpeed := 113 * 0.44704
	shot, err := q.InsertShot(ctx, db.InsertShotParams{
		SessionID: sess.ID, AthleteID: athlete.ID, Seq: 1, Club: "dr",
		BallSpeedMps: 167 * 0.44704, ClubSpeedMps: &clubSpeed, LaunchAngleDeg: 10.9,
		SpinRpm: 2686, CapturedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	evt := events.ShotRecorded{
		EventID: uuid.New(), ShotID: shot.ID, SessionID: sess.ID, AthleteID: athlete.ID,
		Seq: 1, Club: "dr", BallSpeedMps: shot.BallSpeedMps, ClubSpeedMps: shot.ClubSpeedMps,
		LaunchAngleDeg: 10.9, SpinRpm: 2686, CapturedAt: shot.CapturedAt,
	}
	data, _ := json.Marshal(evt)

	t.Run("a redelivered event is processed exactly once", func(t *testing.T) {
		for range 3 { // Pub/Sub may deliver the same event several times
			if err := shots.Handle(ctx, data); err != nil {
				t.Fatal(err)
			}
		}
		var metrics, count int
		var smash float64
		if err := pool.QueryRow(ctx, `SELECT count(*), max(smash_factor) FROM shot_metrics WHERE shot_id = $1`, shot.ID).
			Scan(&metrics, &smash); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `SELECT shot_count FROM session_summaries WHERE session_id = $1`, sess.ID).
			Scan(&count); err != nil {
			t.Fatal(err)
		}
		if metrics != 1 || count != 1 {
			t.Fatalf("metrics rows = %d, shot_count = %d; want 1 and 1", metrics, count)
		}
		if smash < 1.47 || smash > 1.48 { // 167 / 113
			t.Fatalf("smash factor = %.3f", smash)
		}
	})

	t.Run("malformed payloads fail permanently", func(t *testing.T) {
		err := shots.Handle(ctx, []byte(`{not json`))
		if !errors.Is(err, processor.ErrPermanent) {
			t.Fatalf("err = %v, want ErrPermanent", err)
		}
	})
}
