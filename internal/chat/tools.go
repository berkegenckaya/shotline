package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/stats"
	"github.com/berkegenckaya/shotline/internal/units"
)

// Data is what the tools read. *stats.Service implements it; every method
// takes the athlete the request is for and only returns that athlete's data.
type Data interface {
	CheckSession(ctx context.Context, athleteID, sessionID uuid.UUID) error
	ListSessions(ctx context.Context, athleteID uuid.UUID, f stats.SessionFilter) ([]stats.SessionInfo, error)
	Coaching(ctx context.Context, athleteID, sessionID uuid.UUID) (stats.Coaching, error)
	ClubStats(ctx context.Context, athleteID uuid.UUID, f stats.ClubFilter) ([]stats.ClubStats, error)
	ListShots(ctx context.Context, athleteID, sessionID uuid.UUID, cursor string, limit int) (stats.ShotPage, error)
}

// The compiler checks this line: if *stats.Service stops satisfying Data,
// the build fails here rather than where the tools are wired up.
var _ Data = (*stats.Service)(nil)

// ToolSpec describes a tool to the model. Parameters is a JSON schema in
// the strict form: every property required, optional ones nullable, no
// extra properties.
type ToolSpec struct {
	Name        string
	Description string
	Parameters  map[string]any
}

// ToolError is a problem the model caused and can fix: an unknown tool, bad
// arguments, a session that does not exist. Its message is shown to the
// model. Any other error is ours, and the model only learns that the tool
// failed.
type ToolError struct{ Msg string }

func (e *ToolError) Error() string { return e.Msg }

func toolErrorf(format string, args ...any) error {
	return &ToolError{Msg: fmt.Sprintf(format, args...)}
}

// Limits on what one tool call returns, so a single answer cannot fill the
// model's context.
const (
	maxSessions = 20
	maxShots    = 50
)

// Tools are the read-only tools the coach can call.
//
// There is no athlete id among any tool's arguments. Run takes it from the
// caller, who took it from a verified token, so whatever the model writes
// it can only ever read the data of the athlete it is talking to.
type Tools struct {
	data Data
}

// NewTools returns the tools over data.
func NewTools(data Data) *Tools {
	return &Tools{data: data}
}

// Specs describes every tool, in a stable order.
func (t *Tools) Specs() []ToolSpec {
	return toolSpecs
}

// Run executes one tool call for athleteID and returns its result as JSON.
// A *ToolError means the call itself was wrong; see ToolError.
func (t *Tools) Run(ctx context.Context, athleteID uuid.UUID, call ToolCall) (string, error) {
	var (
		out any
		err error
	)
	switch call.Name {
	case "list_sessions":
		out, err = t.listSessions(ctx, athleteID, call.Args)
	case "get_session_summary":
		out, err = t.sessionSummary(ctx, athleteID, call.Args)
	case "get_club_stats":
		out, err = t.clubStats(ctx, athleteID, call.Args)
	case "compare_sessions":
		out, err = t.compareSessions(ctx, athleteID, call.Args)
	case "get_shots":
		out, err = t.shots(ctx, athleteID, call.Args)
	default:
		return "", toolErrorf("unknown tool %q", call.Name)
	}
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("encode %s result: %w", call.Name, err)
	}
	return string(b), nil
}

var toolSpecs = []ToolSpec{
	{
		Name: "list_sessions",
		Description: "List the golfer's practice sessions, newest first, with date, status, " +
			"shot count and clubs hit. Use it to find a session by date before looking at it.",
		Parameters: object(map[string]any{
			"since": nullableDate("Only sessions started on or after this day."),
			"until": nullableDate("Only sessions started on or before this day."),
			"limit": map[string]any{
				"type":        []string{"integer", "null"},
				"description": fmt.Sprintf("How many sessions, 1 to %d. Default 10.", maxSessions),
			},
		}),
	},
	{
		Name:        "get_session_summary",
		Description: "Get the coaching summary written when a session closed: a headline, strengths and things to work on.",
		Parameters:  object(map[string]any{"session_id": sessionID("The session.")}),
	},
	{
		Name: "get_club_stats",
		Description: "Get per-club numbers (carry, offline, spread, ball speed, smash) over the golfer's shots, " +
			"optionally for one club, one session or a date range. Distances are yards, speeds mph. " +
			"Offline is the average landing point from the target line, positive right; spread is its " +
			"standard deviation, smaller is straighter.",
		Parameters: object(map[string]any{
			"club":       nullableClub(),
			"session_id": nullable(sessionID("Only this session.")),
			"since":      nullableDate("Only shots on or after this day."),
			"until":      nullableDate("Only shots on or before this day."),
		}),
	},
	{
		Name:        "compare_sessions",
		Description: "Compare two sessions club by club, with the same numbers as get_club_stats for each.",
		Parameters: object(map[string]any{
			"session_a": sessionID("The first session, usually the earlier one."),
			"session_b": sessionID("The second session."),
			"club":      nullableClub(),
		}),
	},
	{
		Name: "get_shots",
		Description: fmt.Sprintf("List individual shots of a session in the order they were hit, at most %d, "+
			"optionally for one club. Use it to look at single shots; for averages use get_club_stats.", maxShots),
		Parameters: object(map[string]any{
			"session_id": sessionID("The session."),
			"club":       nullableClub(),
		}),
	},
}

func object(props map[string]any) map[string]any {
	required := make([]string, 0, len(props))
	for k := range props {
		required = append(required, k)
	}
	slices.Sort(required) // stable output keeps the request cacheable
	return map[string]any{
		"type":                 "object",
		"properties":           props,
		"required":             required,
		"additionalProperties": false,
	}
}

func nullable(schema map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range schema {
		out[k] = v
	}
	out["type"] = []string{schema["type"].(string), "null"}
	return out
}

func sessionID(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc + " A session id from list_sessions."}
}

func nullableDate(desc string) map[string]any {
	return map[string]any{"type": []string{"string", "null"}, "description": desc + " YYYY-MM-DD, UTC."}
}

func nullableClub() map[string]any {
	return map[string]any{
		"type": []string{"string", "null"},
		"description": "Only this club, by code: dr (driver), 3w, 5w, hy (hybrid), 3i to 9i, " +
			"pw, gw, sw, lw (wedges). Null for all clubs.",
	}
}

// decode reads args strictly: an unknown field is an error the model sees.
func decode(args json.RawMessage, v any) error {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return toolErrorf("invalid arguments: %v", err)
	}
	return nil
}

func parseSession(field, v string) (uuid.UUID, error) {
	id, err := uuid.Parse(v)
	if err != nil {
		return uuid.Nil, toolErrorf("%s %q is not a session id; get ids from list_sessions", field, v)
	}
	return id, nil
}

// dateRange turns inclusive days into [since, before).
func dateRange(since, until *string) (from, before time.Time, err error) {
	day := func(field string, v *string) (time.Time, error) {
		if v == nil || *v == "" {
			return time.Time{}, nil
		}
		d, err := time.Parse(time.DateOnly, *v)
		if err != nil {
			return time.Time{}, toolErrorf("%s %q is not a YYYY-MM-DD date", field, *v)
		}
		return d, nil
	}
	if from, err = day("since", since); err != nil {
		return
	}
	if before, err = day("until", until); err != nil {
		return
	}
	if !before.IsZero() {
		before = before.AddDate(0, 0, 1) // until is inclusive
	}
	return
}

// notFound turns a missing session into an error the model can act on.
func notFound(err error, id uuid.UUID) error {
	if errors.Is(err, stats.ErrSessionNotFound) {
		return toolErrorf("session %s not found", id)
	}
	return err
}

type sessionOut struct {
	ID        uuid.UUID `json:"id"`
	StartedAt string    `json:"started_at"`
	Status    string    `json:"status"`
	Shots     int32     `json:"shots"`
	Clubs     []string  `json:"clubs"`
}

func (t *Tools) listSessions(ctx context.Context, athleteID uuid.UUID, raw json.RawMessage) (any, error) {
	var args struct {
		Since *string `json:"since"`
		Until *string `json:"until"`
		Limit *int    `json:"limit"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	since, before, err := dateRange(args.Since, args.Until)
	if err != nil {
		return nil, err
	}
	limit := 10
	if args.Limit != nil {
		limit = min(max(*args.Limit, 1), maxSessions)
	}
	rows, err := t.data.ListSessions(ctx, athleteID, stats.SessionFilter{Since: since, Before: before, Limit: limit})
	if err != nil {
		return nil, err
	}
	out := make([]sessionOut, 0, len(rows))
	for _, r := range rows {
		out = append(out, sessionOut{
			ID: r.ID, StartedAt: r.StartedAt.UTC().Format(time.RFC3339),
			Status: r.Status, Shots: r.Shots, Clubs: r.Clubs,
		})
	}
	return map[string]any{"sessions": out}, nil
}

func (t *Tools) sessionSummary(ctx context.Context, athleteID uuid.UUID, raw json.RawMessage) (any, error) {
	var args struct {
		SessionID string `json:"session_id"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	id, err := parseSession("session_id", args.SessionID)
	if err != nil {
		return nil, err
	}
	c, err := t.data.Coaching(ctx, athleteID, id)
	if err != nil {
		return nil, notFound(err, id)
	}
	return map[string]any{"status": c.Status, "summary": c.Summary}, nil
}

// clubOut is stats.ClubStats in the units a golfer talks in, rounded to
// what is worth quoting. The model is told to quote numbers as given, so
// it should never need to convert or round anything itself.
type clubOut struct {
	Club            string   `json:"club"`
	Name            string   `json:"name"`
	Shots           int32    `json:"shots"`
	CarryAvgYd      float64  `json:"carry_avg_yd"`
	CarryP10Yd      float64  `json:"carry_p10_yd"`
	CarryP90Yd      float64  `json:"carry_p90_yd"`
	CarryBestYd     float64  `json:"carry_best_yd"`
	TotalAvgYd      float64  `json:"total_avg_yd"`
	OfflineAvgYd    float64  `json:"offline_avg_yd"`
	OfflineSpreadYd *float64 `json:"offline_spread_yd"` // null with one shot
	BallSpeedAvgMph float64  `json:"ball_speed_avg_mph"`
	SmashAvg        *float64 `json:"smash_avg"` // null without club speed
}

func clubsOut(rows []stats.ClubStats) []clubOut {
	out := make([]clubOut, 0, len(rows))
	for _, c := range rows {
		o := clubOut{
			Club: c.Club, Name: coach.ClubName(c.Club), Shots: c.Shots,
			CarryAvgYd: yd(c.Carry.Avg), CarryP10Yd: yd(c.Carry.P10), CarryP90Yd: yd(c.Carry.P90),
			CarryBestYd: yd(c.Carry.Best), TotalAvgYd: yd(c.TotalAvg), OfflineAvgYd: yd(c.LateralAvg),
			BallSpeedAvgMph: round1(units.MpsToMph(c.BallSpeed.Avg)),
		}
		if c.LateralStddev != nil {
			v := yd(*c.LateralStddev)
			o.OfflineSpreadYd = &v
		}
		if c.SmashAvg != nil {
			v := math.Round(*c.SmashAvg*100) / 100
			o.SmashAvg = &v
		}
		out = append(out, o)
	}
	return out
}

func (t *Tools) clubStats(ctx context.Context, athleteID uuid.UUID, raw json.RawMessage) (any, error) {
	var args struct {
		Club      *string `json:"club"`
		SessionID *string `json:"session_id"`
		Since     *string `json:"since"`
		Until     *string `json:"until"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	var f stats.ClubFilter
	var err error
	if f.Since, f.Before, err = dateRange(args.Since, args.Until); err != nil {
		return nil, err
	}
	if args.Club != nil {
		f.Club = *args.Club
	}
	if args.SessionID != nil && *args.SessionID != "" {
		if f.Session, err = parseSession("session_id", *args.SessionID); err != nil {
			return nil, err
		}
		// ClubStats would quietly return nothing for someone else's
		// session; say "not found" instead, the same as every other tool.
		if err := t.data.CheckSession(ctx, athleteID, f.Session); err != nil {
			return nil, notFound(err, f.Session)
		}
	}
	rows, err := t.data.ClubStats(ctx, athleteID, f)
	if err != nil {
		return nil, err
	}
	return map[string]any{"clubs": clubsOut(rows)}, nil
}

func (t *Tools) compareSessions(ctx context.Context, athleteID uuid.UUID, raw json.RawMessage) (any, error) {
	var args struct {
		SessionA string  `json:"session_a"`
		SessionB string  `json:"session_b"`
		Club     *string `json:"club"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	side := func(field, v string) (any, error) {
		id, err := parseSession(field, v)
		if err != nil {
			return nil, err
		}
		if err := t.data.CheckSession(ctx, athleteID, id); err != nil {
			return nil, notFound(err, id)
		}
		f := stats.ClubFilter{Session: id}
		if args.Club != nil {
			f.Club = *args.Club
		}
		rows, err := t.data.ClubStats(ctx, athleteID, f)
		if err != nil {
			return nil, err
		}
		return map[string]any{"session_id": id, "clubs": clubsOut(rows)}, nil
	}
	a, err := side("session_a", args.SessionA)
	if err != nil {
		return nil, err
	}
	b, err := side("session_b", args.SessionB)
	if err != nil {
		return nil, err
	}
	return map[string]any{"session_a": a, "session_b": b}, nil
}

type shotOut struct {
	Seq          int32    `json:"seq"`
	Club         string   `json:"club"`
	BallSpeedMph float64  `json:"ball_speed_mph"`
	LaunchDeg    float64  `json:"launch_deg"`
	SpinRpm      float64  `json:"spin_rpm"`
	CarryYd      *float64 `json:"carry_yd"` // null until processed
	OfflineYd    *float64 `json:"offline_yd"`
	SmashFactor  *float64 `json:"smash_factor"`
}

func (t *Tools) shots(ctx context.Context, athleteID uuid.UUID, raw json.RawMessage) (any, error) {
	var args struct {
		SessionID string  `json:"session_id"`
		Club      *string `json:"club"`
	}
	if err := decode(raw, &args); err != nil {
		return nil, err
	}
	id, err := parseSession("session_id", args.SessionID)
	if err != nil {
		return nil, err
	}
	out := make([]shotOut, 0, maxShots)
	more := false
	cursor := ""
	for {
		page, err := t.data.ListShots(ctx, athleteID, id, cursor, stats.MaxPageSize)
		if err != nil {
			return nil, notFound(err, id)
		}
		for _, s := range page.Shots {
			if args.Club != nil && *args.Club != "" && s.Club != *args.Club {
				continue
			}
			if len(out) == maxShots {
				more = true
				break
			}
			o := shotOut{
				Seq: s.Seq, Club: s.Club, BallSpeedMph: round1(units.MpsToMph(s.BallSpeedMps)),
				LaunchDeg: round1(s.LaunchAngleDeg), SpinRpm: math.Round(s.SpinRpm),
			}
			if m := s.Metrics; m != nil {
				carry, offline := yd(m.CarryM), yd(m.LateralM)
				o.CarryYd, o.OfflineYd = &carry, &offline
				if m.SmashFactor != nil {
					v := math.Round(*m.SmashFactor*100) / 100
					o.SmashFactor = &v
				}
			}
			out = append(out, o)
		}
		if more || page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	return map[string]any{"shots": out, "truncated": more}, nil
}

func yd(m float64) float64 { return round1(units.MetresToYards(m)) }

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// Summarize describes a tool's result in a few words, for showing a tool
// call to the athlete. It returns "" for results it cannot read, such as
// errors, which are shown separately.
func Summarize(tool, result string) string {
	var r struct {
		Sessions  []json.RawMessage     `json:"sessions"`
		Clubs     []struct{ Shots int } `json:"clubs"`
		Shots     []json.RawMessage     `json:"shots"`
		Truncated bool                  `json:"truncated"`
		Status    string                `json:"status"`
		SessionA  *struct {
			Clubs []json.RawMessage `json:"clubs"`
		} `json:"session_a"`
		Error string `json:"error"`
	}
	if json.Unmarshal([]byte(result), &r) != nil || r.Error != "" {
		return ""
	}
	count := func(n int, one, many string) string {
		switch n {
		case 0:
			return "no " + many
		case 1:
			return "1 " + one
		default:
			return fmt.Sprintf("%d %s", n, many)
		}
	}
	switch tool {
	case "list_sessions":
		return count(len(r.Sessions), "session", "sessions")
	case "get_club_stats":
		shots := 0
		for _, c := range r.Clubs {
			shots += c.Shots
		}
		if len(r.Clubs) == 0 {
			return "no shots yet"
		}
		return count(len(r.Clubs), "club", "clubs") + ", " + count(shots, "shot", "shots")
	case "compare_sessions":
		if r.SessionA == nil {
			return ""
		}
		return count(len(r.SessionA.Clubs), "club", "clubs") + " side by side"
	case "get_shots":
		s := count(len(r.Shots), "shot", "shots")
		if r.Truncated {
			s = "first " + s
		}
		return s
	case "get_session_summary":
		switch r.Status {
		case "ready":
			return "notes found"
		case "skipped":
			return "session too short for notes"
		default:
			return "no notes yet"
		}
	}
	return ""
}

// View is what a tool found, shaped for drawing next to the answer: the
// numbers on screen come from the data, not from the model's sentence.
// Kind says which shape it is; the other fields are set accordingly.
type View struct {
	Kind     string        `json:"kind"` // "clubs", "compare", "shots" or "sessions"
	Clubs    []clubOut     `json:"clubs,omitempty"`
	Compare  []compareRow  `json:"compare,omitempty"`
	Shots    []shotOut     `json:"shots,omitempty"`
	Sessions []sessionOut  `json:"sessions,omitempty"`
	A        *sessionLabel `json:"a,omitempty"` // compare: the two sessions
	B        *sessionLabel `json:"b,omitempty"`
}

type sessionLabel struct {
	ID uuid.UUID `json:"id"`
}

// compareRow is one club in both sessions; a side is nil when the club
// was not hit in that session.
type compareRow struct {
	Club string   `json:"club"`
	Name string   `json:"name"`
	A    *clubOut `json:"a"`
	B    *clubOut `json:"b"`
}

// ViewOf turns a tool's result into a View, or nil when there is nothing
// to draw (an error, a summary, an empty result).
func ViewOf(tool, result string) *View {
	switch tool {
	case "list_sessions":
		var r struct {
			Sessions []sessionOut `json:"sessions"`
		}
		if json.Unmarshal([]byte(result), &r) != nil || len(r.Sessions) == 0 {
			return nil
		}
		return &View{Kind: "sessions", Sessions: r.Sessions}
	case "get_club_stats":
		var r struct {
			Clubs []clubOut `json:"clubs"`
		}
		if json.Unmarshal([]byte(result), &r) != nil || len(r.Clubs) == 0 {
			return nil
		}
		return &View{Kind: "clubs", Clubs: r.Clubs}
	case "compare_sessions":
		type side struct {
			SessionID uuid.UUID `json:"session_id"`
			Clubs     []clubOut `json:"clubs"`
		}
		var r struct {
			A side `json:"session_a"`
			B side `json:"session_b"`
		}
		if json.Unmarshal([]byte(result), &r) != nil || len(r.A.Clubs)+len(r.B.Clubs) == 0 {
			return nil
		}
		// Clubs in either session, in the order of the first one that has them.
		rows := []compareRow{}
		index := map[string]int{}
		add := func(c clubOut, first bool) {
			i, ok := index[c.Club]
			if !ok {
				i = len(rows)
				index[c.Club] = i
				rows = append(rows, compareRow{Club: c.Club, Name: c.Name})
			}
			if first {
				rows[i].A = &c
			} else {
				rows[i].B = &c
			}
		}
		for _, c := range r.A.Clubs {
			add(c, true)
		}
		for _, c := range r.B.Clubs {
			add(c, false)
		}
		return &View{Kind: "compare", Compare: rows, A: &sessionLabel{r.A.SessionID}, B: &sessionLabel{r.B.SessionID}}
	case "get_shots":
		var r struct {
			Shots []shotOut `json:"shots"`
		}
		if json.Unmarshal([]byte(result), &r) != nil {
			return nil
		}
		measured := r.Shots[:0]
		for _, s := range r.Shots {
			if s.CarryYd != nil {
				measured = append(measured, s)
			}
		}
		if len(measured) == 0 {
			return nil
		}
		return &View{Kind: "shots", Shots: measured}
	}
	return nil
}
