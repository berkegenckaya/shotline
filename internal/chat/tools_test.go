package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// golfer is an athlete with a device, in a real database.
type golfer struct {
	t       *testing.T
	pool    *pgxpool.Pool
	athlete uuid.UUID
	device  uuid.UUID
}

func newGolfer(t *testing.T, pool *pgxpool.Pool) *golfer {
	t.Helper()
	athlete := newAthlete(t, pool)
	d, err := db.New(pool).CreateDevice(context.Background(), db.CreateDeviceParams{
		AthleteID: athlete, Name: "bay", ApiKeyHash: []byte(uuid.NewString()),
	})
	if err != nil {
		t.Fatal(err)
	}
	return &golfer{t: t, pool: pool, athlete: athlete, device: d.ID}
}

// session records a session with processed shots: n shots per club, each
// carrying carryM metres and landing lateralM metres right of target.
func (g *golfer) session(n int, clubs map[string][2]float64) uuid.UUID {
	g.t.Helper()
	ctx := context.Background()
	q := db.New(g.pool)
	s, err := q.CreateSession(ctx, db.CreateSessionParams{AthleteID: g.athlete, DeviceID: g.device})
	if err != nil {
		g.t.Fatal(err)
	}
	codes := make([]string, 0, len(clubs))
	for c := range clubs {
		codes = append(codes, c)
	}
	slices.Sort(codes)
	seq := int32(0)
	for _, club := range codes {
		for range n {
			seq++
			shot, err := q.InsertShot(ctx, db.InsertShotParams{
				SessionID: s.ID, AthleteID: g.athlete, Seq: seq, Club: club,
				BallSpeedMps: 50, LaunchAngleDeg: 16, SpinRpm: 7000, CapturedAt: time.Now(),
			})
			if err != nil {
				g.t.Fatal(err)
			}
			if err := q.InsertShotMetrics(ctx, db.InsertShotMetricsParams{
				ShotID: shot.ID, CarryM: clubs[club][0], TotalM: clubs[club][0] + 5, ApexM: 25,
				LateralM: clubs[club][1], FlightTimeS: 6, ModelVersion: "test",
			}); err != nil {
				g.t.Fatal(err)
			}
		}
	}
	return s.ID
}

func run(t *testing.T, tools *chat.Tools, athlete uuid.UUID, name string, args any) (map[string]any, error) {
	t.Helper()
	b, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	out, err := tools.Run(context.Background(), athlete, chat.ToolCall{ID: "c", Name: name, Args: b})
	if err != nil {
		return nil, err
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("%s returned invalid JSON %q: %v", name, out, err)
	}
	return v, nil
}

// isToolError reports whether err is one the model is shown, and that its
// message mentions want.
func isToolError(err error, want string) bool {
	var te *chat.ToolError
	return errors.As(err, &te) && strings.Contains(te.Msg, want)
}

func TestTools(t *testing.T) {
	pool, _ := pgtest.New(t)
	tools := chat.NewTools(stats.NewService(pool))

	me := newGolfer(t, pool)
	// 137.16 m is exactly 150 yd, 9.144 m is 10 yd.
	older := me.session(3, map[string][2]float64{"7i": {137.16, 9.144}})
	newer := me.session(30, map[string][2]float64{"7i": {146.304, 0}, "dr": {228.6, 0}})

	stranger := newGolfer(t, pool)
	theirs := stranger.session(3, map[string][2]float64{"7i": {120, 0}})

	t.Run("list_sessions lists only the caller's sessions, newest first", func(t *testing.T) {
		got, err := run(t, tools, me.athlete, "list_sessions", map[string]any{"since": nil, "until": nil, "limit": nil})
		if err != nil {
			t.Fatal(err)
		}
		sessions := got["sessions"].([]any)
		if len(sessions) != 2 {
			t.Fatalf("sessions = %v, want 2", sessions)
		}
		first := sessions[0].(map[string]any)
		if first["id"] != newer.String() || first["shots"] != 60.0 {
			t.Errorf("newest = %v, want %s with 60 shots", first, newer)
		}
	})

	t.Run("get_club_stats speaks yards", func(t *testing.T) {
		got, err := run(t, tools, me.athlete, "get_club_stats",
			map[string]any{"club": "7i", "session_id": older.String(), "since": nil, "until": nil})
		if err != nil {
			t.Fatal(err)
		}
		clubs := got["clubs"].([]any)
		if len(clubs) != 1 {
			t.Fatalf("clubs = %v, want only 7i", clubs)
		}
		c := clubs[0].(map[string]any)
		if c["carry_avg_yd"] != 150.0 || c["offline_avg_yd"] != 10.0 || c["name"] != "7 iron" {
			t.Errorf("7i = %v, want 150 yd carry, 10 yd right", c)
		}
	})

	t.Run("compare_sessions returns both sides", func(t *testing.T) {
		got, err := run(t, tools, me.athlete, "compare_sessions",
			map[string]any{"session_a": older.String(), "session_b": newer.String(), "club": "7i"})
		if err != nil {
			t.Fatal(err)
		}
		carry := func(side string) any {
			return got[side].(map[string]any)["clubs"].([]any)[0].(map[string]any)["carry_avg_yd"]
		}
		if carry("session_a") != 150.0 || carry("session_b") != 160.0 {
			t.Errorf("carries = %v, %v; want 150 and 160", carry("session_a"), carry("session_b"))
		}
	})

	t.Run("get_shots filters by club and stops at 50", func(t *testing.T) {
		got, err := run(t, tools, me.athlete, "get_shots", map[string]any{"session_id": newer.String(), "club": "dr"})
		if err != nil {
			t.Fatal(err)
		}
		if shots := got["shots"].([]any); len(shots) != 30 || got["truncated"] != false {
			t.Errorf("driver shots = %d (truncated %v), want 30 and not truncated", len(shots), got["truncated"])
		}
		got, err = run(t, tools, me.athlete, "get_shots", map[string]any{"session_id": newer.String(), "club": nil})
		if err != nil {
			t.Fatal(err)
		}
		if shots := got["shots"].([]any); len(shots) != 50 || got["truncated"] != true {
			t.Errorf("all shots = %d (truncated %v), want 50 and truncated", len(shots), got["truncated"])
		}
	})

	// The athlete id is not an argument, so the only way to reach someone
	// else's data would be to name their session. Every tool must treat
	// that session as if it did not exist.
	t.Run("another athlete's session is not found by any tool", func(t *testing.T) {
		calls := map[string]map[string]any{
			"get_session_summary": {"session_id": theirs.String()},
			"get_club_stats":      {"club": nil, "session_id": theirs.String(), "since": nil, "until": nil},
			"compare_sessions":    {"session_a": older.String(), "session_b": theirs.String(), "club": nil},
			"get_shots":           {"session_id": theirs.String(), "club": nil},
		}
		for name, args := range calls {
			if _, err := run(t, tools, me.athlete, name, args); !isToolError(err, "not found") {
				t.Errorf("%s on another athlete's session: err = %v, want a not-found ToolError", name, err)
			}
		}
	})

	t.Run("mistakes come back as errors the model can fix", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			args any
			want string
		}{
			{"no_such_tool", map[string]any{}, "unknown tool"},
			{"get_shots", map[string]any{"session_id": "last week", "club": nil}, "not a session id"},
			{"get_shots", map[string]any{"session_id": newer.String(), "athlete_id": stranger.athlete.String()}, "invalid arguments"},
			{"list_sessions", map[string]any{"since": "yesterday", "until": nil, "limit": nil}, "not a YYYY-MM-DD date"},
		} {
			if _, err := run(t, tools, me.athlete, tc.name, tc.args); !isToolError(err, tc.want) {
				t.Errorf("%s(%v): err = %v, want a ToolError mentioning %q", tc.name, tc.args, err, tc.want)
			}
		}
	})
}

// Strict tool schemas must list every property as required and allow no
// others; the provider rejects the request otherwise.
func TestToolSpecsAreStrict(t *testing.T) {
	tools := chat.NewTools(nil)
	for _, spec := range tools.Specs() {
		p := spec.Parameters
		props := p["properties"].(map[string]any)
		required := p["required"].([]string)
		if len(required) != len(props) || p["additionalProperties"] != false {
			t.Errorf("%s: required %v of %d properties, additionalProperties %v",
				spec.Name, required, len(props), p["additionalProperties"])
		}
		for _, r := range required {
			if _, ok := props[r]; !ok {
				t.Errorf("%s: %q is required but not a property", spec.Name, r)
			}
		}
		if spec.Description == "" {
			t.Errorf("%s has no description", spec.Name)
		}
		if _, err := json.Marshal(p); err != nil {
			t.Errorf("%s: %v", spec.Name, fmt.Errorf("schema does not encode: %w", err))
		}
	}
}

func TestSummarize(t *testing.T) {
	for _, tc := range []struct{ tool, result, want string }{
		{"list_sessions", `{"sessions":[{},{},{}]}`, "3 sessions"},
		{"list_sessions", `{"sessions":[]}`, "no sessions"},
		{"get_club_stats", `{"clubs":[{"shots":10},{"shots":1}]}`, "2 clubs, 11 shots"},
		{"get_club_stats", `{"clubs":[]}`, "no shots yet"},
		{"compare_sessions", `{"session_a":{"clubs":[{}]},"session_b":{"clubs":[]}}`, "1 club side by side"},
		{"get_shots", `{"shots":[{}],"truncated":false}`, "1 shot"},
		{"get_shots", `{"shots":[{},{}],"truncated":true}`, "first 2 shots"},
		{"get_session_summary", `{"status":"ready","summary":{}}`, "notes found"},
		{"get_shots", `{"error":"session x not found"}`, ""},
		{"get_shots", `not json`, ""},
	} {
		if got := chat.Summarize(tc.tool, tc.result); got != tc.want {
			t.Errorf("Summarize(%s, %s) = %q, want %q", tc.tool, tc.result, got, tc.want)
		}
	}
}

func TestViewOf(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	compare := fmt.Sprintf(`{"session_a":{"session_id":%q,"clubs":[{"club":"dr","carry_avg_yd":230},{"club":"7i","carry_avg_yd":150}]},
		"session_b":{"session_id":%q,"clubs":[{"club":"dr","carry_avg_yd":240},{"club":"pw","carry_avg_yd":110}]}}`, a, b)
	v := chat.ViewOf("compare_sessions", compare)
	if v == nil || v.Kind != "compare" || len(v.Compare) != 3 || v.A.ID != a || v.B.ID != b {
		t.Fatalf("compare view = %+v", v)
	}
	// Clubs keep the first session's order; a club hit in only one session
	// has an empty other side.
	if dr, iron, pw := v.Compare[0], v.Compare[1], v.Compare[2]; dr.Club != "dr" || dr.A == nil || dr.B == nil ||
		iron.Club != "7i" || iron.B != nil || pw.Club != "pw" || pw.A != nil {
		t.Errorf("compare rows = %+v", v.Compare)
	}

	if v := chat.ViewOf("get_shots", `{"shots":[{"seq":1,"carry_yd":null},{"seq":2,"carry_yd":150,"offline_yd":-3}]}`); v == nil || len(v.Shots) != 1 || v.Shots[0].Seq != 2 {
		t.Errorf("shots view = %+v, want only the processed shot", v)
	}
	for tool, result := range map[string]string{
		"get_club_stats":      `{"clubs":[]}`,
		"get_shots":           `{"error":"session x not found"}`,
		"get_session_summary": `{"status":"ready"}`,
		"list_sessions":       `{"sessions":[]}`,
	} {
		if v := chat.ViewOf(tool, result); v != nil {
			t.Errorf("ViewOf(%s, %s) = %+v, want nil", tool, result, v)
		}
	}
}
