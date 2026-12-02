package ingest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/ingest"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
)

// env is one running API backed by a real database.
type env struct {
	t    *testing.T
	pool *pgxpool.Pool
	srv  *httptest.Server
	key  string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	pool, _ := pgtest.New(t)

	mux := http.NewServeMux()
	ingest.NewHandler(ingest.NewService(pool), slog.New(slog.NewTextHandler(io.Discard, nil))).Register(mux)
	mux.HandleFunc("/", httpx.NotFound)
	// Traced as in ingest-api, so a test can follow a traceparent header
	// into the outbox.
	srv := httptest.NewServer(httpx.Trace("ingest-test")(mux))
	t.Cleanup(srv.Close)

	e := &env{t: t, pool: pool, srv: srv}
	e.key = e.newDevice()
	return e
}

func (e *env) newDevice() string {
	e.t.Helper()
	ctx := context.Background()
	q := db.New(e.pool)
	a, err := q.CreateAthlete(ctx, db.CreateAthleteParams{Name: "Test Golfer", Handedness: "right"})
	if err != nil {
		e.t.Fatal(err)
	}
	key, hash, err := auth.NewAPIKey()
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := q.CreateDevice(ctx, db.CreateDeviceParams{AthleteID: a.ID, Name: "bay", ApiKeyHash: hash}); err != nil {
		e.t.Fatal(err)
	}
	return key
}

type reply struct {
	status int
	header http.Header
	raw    []byte
	body   map[string]any
}

func (e *env) post(key, path, idemKey, body string) reply {
	e.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, e.srv.URL+path, strings.NewReader(body))
	if err != nil {
		e.t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if idemKey != "" {
		req.Header.Set("Idempotency-Key", idemKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		e.t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	return reply{status: resp.StatusCode, header: resp.Header, raw: raw, body: m}
}

func (e *env) startSession() string {
	e.t.Helper()
	r := e.post(e.key, "/v1/sessions", "", "")
	if r.status != http.StatusCreated {
		e.t.Fatalf("start session: %d %v", r.status, r.body)
	}
	return r.body["id"].(string)
}

func (e *env) count(sql string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.pool.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func shotJSON(seq int, speedMph float64) string {
	return fmt.Sprintf(`{"seq":%d,"club":"7i","ball_speed_mph":%g,"launch_angle_deg":16.3,`+
		`"launch_direction_deg":-1.2,"spin_rpm":7097,"spin_axis_deg":2.5,"captured_at":%q}`,
		seq, speedMph, time.Now().UTC().Format(time.RFC3339))
}

func TestIngest(t *testing.T) {
	e := newEnv(t)

	t.Run("rejects missing and wrong api keys", func(t *testing.T) {
		if r := e.post("", "/v1/sessions", "", ""); r.status != http.StatusUnauthorized {
			t.Fatalf("no key: status %d", r.status)
		}
		if r := e.post("slk_not-a-real-key", "/v1/sessions", "", ""); r.status != http.StatusUnauthorized {
			t.Fatalf("bad key: status %d", r.status)
		}
	})

	t.Run("records a shot with its outbox event in one transaction", func(t *testing.T) {
		sid := e.startSession()
		r := e.post(e.key, "/v1/sessions/"+sid+"/shots", "shot-a1", shotJSON(1, 120))
		if r.status != http.StatusCreated {
			t.Fatalf("status %d: %v", r.status, r.body)
		}
		// Stored in m/s: 120 mph = 53.6448 m/s.
		if got := r.body["ball_speed_mps"].(float64); got < 53.64 || got > 53.65 {
			t.Fatalf("ball_speed_mps = %v", got)
		}
		if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'shots.recorded' AND ordering_key = $1`, sid); n != 1 {
			t.Fatalf("outbox rows = %d, want 1", n)
		}
	})

	t.Run("a retried request is replayed, not executed twice", func(t *testing.T) {
		sid := e.startSession()
		path := "/v1/sessions/" + sid + "/shots"
		first := e.post(e.key, path, "retry-1", shotJSON(1, 100))
		second := e.post(e.key, path, "retry-1", shotJSON(1, 100))

		if first.status != http.StatusCreated || second.status != http.StatusCreated {
			t.Fatalf("statuses %d, %d", first.status, second.status)
		}
		if second.header.Get("Idempotent-Replayed") != "true" {
			t.Fatal("second response not marked as replayed")
		}
		if !bytes.Equal(first.raw, second.raw) {
			t.Fatalf("replayed body differs:\n first: %s\nsecond: %s", first.raw, second.raw)
		}
		if n := e.count(`SELECT count(*) FROM shots WHERE session_id = $1`, sid); n != 1 {
			t.Fatalf("shots = %d, want 1", n)
		}
		if n := e.count(`SELECT count(*) FROM outbox WHERE ordering_key = $1`, sid); n != 1 {
			t.Fatalf("outbox rows = %d, want 1", n)
		}
	})

	t.Run("concurrent retries with the same key create one shot", func(t *testing.T) {
		sid := e.startSession()
		path := "/v1/sessions/" + sid + "/shots"
		body := shotJSON(1, 110)

		var wg sync.WaitGroup
		statuses := make([]int, 10)
		for i := range statuses {
			wg.Go(func() {
				statuses[i] = e.post(e.key, path, "race-1", body).status
			})
		}
		wg.Wait()

		for i, s := range statuses {
			if s != http.StatusCreated {
				t.Fatalf("request %d: status %d", i, s)
			}
		}
		if n := e.count(`SELECT count(*) FROM shots WHERE session_id = $1`, sid); n != 1 {
			t.Fatalf("shots = %d, want 1", n)
		}
	})

	t.Run("same key with a different body is rejected", func(t *testing.T) {
		sid := e.startSession()
		path := "/v1/sessions/" + sid + "/shots"
		e.post(e.key, path, "reuse-1", shotJSON(1, 100))
		if r := e.post(e.key, path, "reuse-1", shotJSON(2, 100)); r.status != http.StatusUnprocessableEntity {
			t.Fatalf("status %d, want 422", r.status)
		}
	})

	t.Run("duplicate seq under a new key is a conflict", func(t *testing.T) {
		sid := e.startSession()
		path := "/v1/sessions/" + sid + "/shots"
		e.post(e.key, path, "seq-a", shotJSON(1, 100))
		if r := e.post(e.key, path, "seq-b", shotJSON(1, 101)); r.status != http.StatusConflict {
			t.Fatalf("status %d, want 409", r.status)
		}
	})

	t.Run("invalid shots report every bad field", func(t *testing.T) {
		sid := e.startSession()
		r := e.post(e.key, "/v1/sessions/"+sid+"/shots", "bad-1",
			`{"seq":0,"club":"putter","ball_speed_mph":900,"launch_angle_deg":10,"spin_rpm":3000,"captured_at":"2026-01-01T00:00:00Z"}`)
		if r.status != http.StatusUnprocessableEntity {
			t.Fatalf("status %d, want 422", r.status)
		}
		errs, _ := r.body["errors"].(map[string]any)
		for _, f := range []string{"seq", "club", "ball_speed_mph"} {
			if _, ok := errs[f]; !ok {
				t.Errorf("missing error for %q in %v", f, errs)
			}
		}
	})

	t.Run("shots require an idempotency key", func(t *testing.T) {
		sid := e.startSession()
		if r := e.post(e.key, "/v1/sessions/"+sid+"/shots", "", shotJSON(1, 100)); r.status != http.StatusBadRequest {
			t.Fatalf("status %d, want 400", r.status)
		}
	})

	t.Run("closing emits one event and blocks further shots", func(t *testing.T) {
		sid := e.startSession()
		e.post(e.key, "/v1/sessions/"+sid+"/shots", "c-1", shotJSON(1, 100))

		for range 2 { // closing twice is safe
			if r := e.post(e.key, "/v1/sessions/"+sid+"/close", "", ""); r.status != http.StatusOK {
				t.Fatalf("close: status %d", r.status)
			}
		}
		if n := e.count(`SELECT count(*) FROM outbox WHERE topic = 'sessions.closed' AND ordering_key = $1`, sid); n != 1 {
			t.Fatalf("sessions.closed events = %d, want 1", n)
		}
		if r := e.post(e.key, "/v1/sessions/"+sid+"/shots", "c-2", shotJSON(2, 100)); r.status != http.StatusConflict {
			t.Fatalf("shot after close: status %d, want 409", r.status)
		}
	})

	t.Run("another device's session looks like it does not exist", func(t *testing.T) {
		sid := e.startSession()
		other := e.newDevice()
		if r := e.post(other, "/v1/sessions/"+sid+"/shots", "x-1", shotJSON(1, 100)); r.status != http.StatusNotFound {
			t.Fatalf("status %d, want 404", r.status)
		}
	})

	t.Run("unknown routes return problem json", func(t *testing.T) {
		r := e.post(e.key, "/v1/nope", "", "")
		if r.status != http.StatusNotFound || r.body["status"] != float64(404) {
			t.Fatalf("got %d %v", r.status, r.body)
		}
	})
}

func TestOutboxCarriesTheRequestTrace(t *testing.T) {
	otel.SetTextMapPropagator(propagation.TraceContext{})
	t.Cleanup(func() { otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator()) })
	e := newEnv(t)
	sid := e.startSession()

	// The caller is inside trace 4bf9…4736; the shot's event must stay in it.
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		e.srv.URL+"/v1/sessions/"+sid+"/shots", strings.NewReader(shotJSON(1, 110)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+e.key)
	req.Header.Set("Idempotency-Key", "traced-1")
	req.Header.Set("traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status %d", resp.StatusCode)
	}

	var raw []byte
	if err := e.pool.QueryRow(context.Background(),
		`SELECT attributes FROM outbox WHERE topic = 'shots.recorded' AND ordering_key = $1`, sid).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var attrs map[string]string
	if err := json.Unmarshal(raw, &attrs); err != nil {
		t.Fatal(err)
	}
	// traceparent = version-traceid-spanid-flags
	parts := strings.Split(attrs["traceparent"], "-")
	if len(parts) != 4 || parts[1] != traceID {
		t.Fatalf("outbox traceparent = %q, want trace %s", attrs["traceparent"], traceID)
	}
	if attrs["event_id"] == "" {
		t.Error("the trace must not replace the existing attributes")
	}
}
