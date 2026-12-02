package live_test

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/ingest"
	"github.com/berkegenckaya/shotline/internal/live"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

type sseEvent struct {
	name string
	data string
}

// readEvents parses an SSE stream into a channel, one event per blank-line
// separated block; comments and retry lines are skipped.
func readEvents(resp *http.Response) <-chan sseEvent {
	out := make(chan sseEvent)
	go func() {
		defer close(out)
		sc := bufio.NewScanner(resp.Body)
		var ev sseEvent
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if ev.name != "" {
					out <- ev
				}
				ev = sseEvent{}
			case strings.HasPrefix(line, "event: "):
				ev.name = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				ev.data = strings.TrimPrefix(line, "data: ")
			}
		}
	}()
	return out
}

func next(t *testing.T, events <-chan sseEvent) sseEvent {
	t.Helper()
	select {
	case ev, ok := <-events:
		if !ok {
			t.Fatal("stream ended, want another event")
		}
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for an event")
	}
	return sseEvent{}
}

func TestStream(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()
	q := db.New(pool)

	athlete, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: "Watcher", Handedness: "right"})
	if err != nil {
		t.Fatal(err)
	}
	key, hash, err := auth.NewAPIKey()
	if err != nil {
		t.Fatal(err)
	}
	device, err := q.CreateDevice(ctx, db.CreateDeviceParams{AthleteID: athlete.ID, Name: "bay", ApiKeyHash: hash})
	if err != nil {
		t.Fatal(err)
	}
	session, err := q.CreateSession(ctx, db.CreateSessionParams{AthleteID: athlete.ID, DeviceID: device.ID})
	if err != nil {
		t.Fatal(err)
	}
	addShot := func(seq int32) uuid.UUID {
		shot, err := q.InsertShot(ctx, db.InsertShotParams{
			SessionID: session.ID, AthleteID: athlete.ID, Seq: seq, Club: "7i",
			BallSpeedMps: 53, LaunchAngleDeg: 16, SpinRpm: 7000, CapturedAt: time.Now(),
		})
		if err != nil {
			t.Fatal(err)
		}
		return shot.ID
	}
	addShot(1)
	addShot(2)

	hub := live.NewHub(quiet, live.DefaultBuffer)
	shutdown := make(chan struct{})
	h := live.NewHandler(hub, stats.NewService(pool), auth.NewTokens(auth.PurposeWatch, []byte("secret"), time.Hour), quiet, shutdown)
	mux := http.NewServeMux()
	h.Register(mux, ingest.NewService(pool))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	// issue requests a watch token and returns the status and decoded body.
	issue := func(apiKey string, sessionID uuid.UUID) (int, map[string]string) {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/sessions/"+sessionID.String()+"/watch-token", nil)
		if apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+apiKey)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var body map[string]string
		_ = json.NewDecoder(resp.Body).Decode(&body)
		return resp.StatusCode, body
	}
	// open starts a GET; the body is closed when the (sub)test ends.
	open := func(path string) *http.Response {
		t.Helper()
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		return resp
	}

	t.Run("watch token needs the owner's device key", func(t *testing.T) {
		if status, _ := issue("", session.ID); status != http.StatusUnauthorized {
			t.Errorf("no key: status %d, want 401", status)
		}
		if status, _ := issue(key, uuid.New()); status != http.StatusNotFound {
			t.Errorf("unknown session: status %d, want 404", status)
		}
	})

	t.Run("stream rejects missing and mismatched tokens", func(t *testing.T) {
		noToken := open("/v1/sessions/" + session.ID.String() + "/live") //nolint:bodyclose // closed in open's cleanup
		if noToken.StatusCode != http.StatusUnauthorized {
			t.Errorf("no token: status %d, want 401", noToken.StatusCode)
		}
		// A valid token for one session must not open another.
		_, body := issue(key, session.ID)
		otherSession := open("/v1/sessions/" + uuid.NewString() + "/live?token=" + body["token"]) //nolint:bodyclose // closed in open's cleanup
		if otherSession.StatusCode != http.StatusUnauthorized {
			t.Errorf("other session: status %d, want 401", otherSession.StatusCode)
		}
	})

	t.Run("catches up, then streams processed shots", func(t *testing.T) {
		status, body := issue(key, session.ID)
		if status != http.StatusCreated {
			t.Fatalf("issue token: status %d", status)
		}
		stream := open(body["stream_url"]) //nolint:bodyclose // closed in open's cleanup
		if ct := stream.Header.Get("Content-Type"); ct != "text/event-stream" {
			t.Fatalf("content type %q, want text/event-stream", ct)
		}
		events := readEvents(stream)

		for _, wantSeq := range []int32{1, 2} {
			ev := next(t, events)
			var shot stats.Shot
			if err := json.Unmarshal([]byte(ev.data), &shot); err != nil || ev.name != "shot" || shot.Seq != wantSeq {
				t.Fatalf("got %s %s, want shot seq %d", ev.name, ev.data, wantSeq)
			}
		}
		if ev := next(t, events); ev.name != "ready" || ev.data != `{"shots":2}` {
			t.Fatalf("got %s %s, want ready with 2 shots", ev.name, ev.data)
		}

		// What the processor does after computing metrics, minus Postgres:
		// the hub's Listen is covered by its own test.
		id := addShot(3)
		hub.Publish(live.Event{SessionID: session.ID, ShotID: id})

		ev := next(t, events)
		var shot stats.Shot
		if err := json.Unmarshal([]byte(ev.data), &shot); err != nil || ev.name != "shot" || shot.ID != id {
			t.Fatalf("got %s %s, want live shot %s", ev.name, ev.data, id)
		}
	})

	t.Run("sends the coaching summary live and on reconnect", func(t *testing.T) {
		_, body := issue(key, session.ID)
		evs := readEvents(open(body["stream_url"])) //nolint:bodyclose // closed in open's cleanup
		for ev := next(t, evs); ev.name != "ready"; ev = next(t, evs) {
			if ev.name == "summary" {
				t.Fatal("no summary may be sent before the session is coached")
			}
		}

		data, _ := json.Marshal(coach.Summary{Headline: "Nice and straight."})
		model, version := "fake", coach.PromptVersion
		if err := q.SaveSessionCoaching(ctx, db.SaveSessionCoachingParams{
			SessionID: session.ID, ShotCount: 3, Status: "ready", Coaching: data,
			CoachModel: &model, PromptVersion: &version,
		}); err != nil {
			t.Fatal(err)
		}
		hub.Publish(live.Event{SessionID: session.ID, Channel: events.SessionSummaryChannel})

		ev := next(t, evs)
		var c stats.Coaching
		if err := json.Unmarshal([]byte(ev.data), &c); err != nil || ev.name != "summary" ||
			c.Status != "ready" || c.Summary.Headline != "Nice and straight." {
			t.Fatalf("got %s %s, want the summary", ev.name, ev.data)
		}

		// A page opened after the summary was stored gets it in the catch-up.
		_, body = issue(key, session.ID)
		evs = readEvents(open(body["stream_url"])) //nolint:bodyclose // closed in open's cleanup
		got := ""
		for ev := next(t, evs); ev.name != "ready"; ev = next(t, evs) {
			got = ev.name
		}
		if got != "summary" {
			t.Fatalf("last catch-up event before ready = %q, want summary", got)
		}
	})

	t.Run("watch page is served with a link from the token response", func(t *testing.T) {
		_, body := issue(key, session.ID)
		want := "/watch/" + session.ID.String() + "?token=" + body["token"]
		if body["watch_url"] != want {
			t.Fatalf("watch_url = %q, want %q", body["watch_url"], want)
		}
		page := open(body["watch_url"]) //nolint:bodyclose // closed in open's cleanup
		if page.StatusCode != http.StatusOK || !strings.HasPrefix(page.Header.Get("Content-Type"), "text/html") {
			t.Fatalf("status %d, content type %q", page.StatusCode, page.Header.Get("Content-Type"))
		}
		// The token sits in the URL: it must not leak through Referer, and
		// the page must not be able to load or send anything elsewhere.
		if got := page.Header.Get("Referrer-Policy"); got != "no-referrer" {
			t.Errorf("Referrer-Policy = %q, want no-referrer", got)
		}
		if csp := page.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "connect-src 'self'") {
			t.Errorf("Content-Security-Policy = %q", csp)
		}
	})

	t.Run("server shutdown ends open streams", func(t *testing.T) {
		_, body := issue(key, session.ID)
		events := readEvents(open(body["stream_url"])) //nolint:bodyclose // closed in open's cleanup
		for ev := next(t, events); ev.name != "ready"; ev = next(t, events) {
		}

		close(shutdown)

		select {
		case _, ok := <-events:
			if ok {
				t.Fatal("got an event, want the stream to end")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stream still open after shutdown")
		}
		// Every open stream ends, each on its own goroutine; give the
		// others a moment to run their deferred unsubscribe.
		deadline := time.Now().Add(5 * time.Second)
		for hub.Subscribers(session.ID) != 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if n := hub.Subscribers(session.ID); n != 0 {
			t.Errorf("subscribers = %d after shutdown, want 0", n)
		}
	})
}
