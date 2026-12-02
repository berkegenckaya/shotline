package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// stubData answers every tool from memory and records which athlete each
// call was made for. The loop tests need no database.
type stubData struct {
	mu       sync.Mutex
	athletes []uuid.UUID
	fail     error // returned by ListSessions when set
	slow     time.Duration
}

func (d *stubData) saw(ctx context.Context, athlete uuid.UUID) error {
	d.mu.Lock()
	d.athletes = append(d.athletes, athlete)
	d.mu.Unlock()
	select {
	case <-time.After(d.slow):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *stubData) CheckSession(ctx context.Context, athlete, _ uuid.UUID) error {
	return d.saw(ctx, athlete)
}

func (d *stubData) ListSessions(ctx context.Context, athlete uuid.UUID, _ stats.SessionFilter) ([]stats.SessionInfo, error) {
	if err := d.saw(ctx, athlete); err != nil {
		return nil, err
	}
	if d.fail != nil {
		return nil, d.fail
	}
	return []stats.SessionInfo{{ID: uuid.New(), Status: "closed", Shots: 40, Clubs: []string{"7i"}}}, nil
}

func (d *stubData) Coaching(ctx context.Context, athlete, _ uuid.UUID) (stats.Coaching, error) {
	return stats.Coaching{Status: "ready"}, d.saw(ctx, athlete)
}

func (d *stubData) ClubStats(ctx context.Context, athlete uuid.UUID, _ stats.ClubFilter) ([]stats.ClubStats, error) {
	return []stats.ClubStats{{Club: "7i", Shots: 40}}, d.saw(ctx, athlete)
}

func (d *stubData) ListShots(ctx context.Context, athlete, _ uuid.UUID, _ string, _ int) (stats.ShotPage, error) {
	return stats.ShotPage{}, d.saw(ctx, athlete)
}

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func call(id, name, args string) chat.ToolCall {
	return chat.ToolCall{ID: id, Name: name, Args: json.RawMessage(args)}
}

// events collects what the agent streams.
type events struct{ list []chat.Event }

func (e *events) emit(ev chat.Event) { e.list = append(e.list, ev) }

func (e *events) text() string {
	var b strings.Builder
	for _, ev := range e.list {
		if ev.Kind == chat.EventText {
			b.WriteString(ev.Text)
		}
	}
	return b.String()
}

func newAgent(model chat.Model, data chat.Data, mutate func(*chat.Limits)) *chat.Agent {
	limits := chat.DefaultLimits()
	limits.StepTimeout, limits.ToolTimeout = time.Second, 200*time.Millisecond
	if mutate != nil {
		mutate(&limits)
	}
	return chat.NewAgent(model, chat.NewTools(data), limits, quiet)
}

func roles(msgs []chat.Message) string {
	r := make([]string, len(msgs))
	for i, m := range msgs {
		r[i] = string(m.Role)
	}
	return strings.Join(r, ",")
}

func TestAgentAnswersWithoutTools(t *testing.T) {
	model := chat.NewScripted(chat.Say("Hello! Ask me about your clubs.", 0.001))
	var ev events
	turn, err := newAgent(model, &stubData{}, nil).Answer(context.Background(), uuid.New(), nil, "hi", ev.emit)
	if err != nil {
		t.Fatal(err)
	}
	if roles(turn) != "user,assistant" || turn[1].Text != "Hello! Ask me about your clubs." {
		t.Fatalf("turn = %+v", turn)
	}
	if ev.text() != turn[1].Text {
		t.Errorf("streamed %q, want the reply", ev.text())
	}
	req := model.Requests()[0]
	if len(req.Tools) != 5 || !strings.Contains(req.System, "Today is") {
		t.Errorf("first request: %d tools, system %q", len(req.Tools), req.System)
	}
}

func TestAgentRunsToolsAndFeedsResultsBack(t *testing.T) {
	athlete := uuid.New()
	data := &stubData{}
	model := chat.NewScripted(
		chat.CallTools(0.001,
			call("a", "list_sessions", `{"since":null,"until":null,"limit":null}`),
			call("b", "get_club_stats", `{"club":"7i","session_id":null,"since":null,"until":null}`)),
		chat.Say("You hit 40 shots with your 7 iron.", 0.001),
	)
	history := []chat.Message{{Role: chat.RoleUser, Text: "earlier"}, {Role: chat.RoleAssistant, Text: "reply"}}
	var ev events

	turn, err := newAgent(model, data, nil).Answer(context.Background(), athlete, history, "how is my 7i?", ev.emit)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(turn); got != "user,assistant,tool,tool,assistant" {
		t.Fatalf("turn roles = %s", got)
	}
	// Results come back in the order the calls were made, whichever
	// finished first.
	if turn[2].ToolCallID != "a" || turn[3].ToolCallID != "b" || !strings.Contains(turn[3].Text, `"club":"7i"`) {
		t.Errorf("tool results = %+v", turn[2:4])
	}

	reqs := model.Requests()
	if len(reqs) != 2 {
		t.Fatalf("%d model calls, want 2", len(reqs))
	}
	if got := roles(reqs[1].Messages); got != "user,assistant,user,assistant,tool,tool" {
		t.Errorf("second call saw %s, want history + question + calls + results", got)
	}

	// The model never chose the athlete: every tool ran for the caller's.
	for _, a := range data.athletes {
		if a != athlete {
			t.Errorf("a tool ran for athlete %s, want %s", a, athlete)
		}
	}
	var started, ended int
	for _, e := range ev.list {
		switch e.Kind {
		case chat.EventToolStart:
			started++
		case chat.EventToolEnd:
			ended++
			want := map[string]string{"a": "1 session", "b": "1 club, 40 shots"}[e.ID]
			if e.Summary != want {
				t.Errorf("tool_end %s summary = %q, want %q", e.ID, e.Summary, want)
			}
		}
	}
	if started != 2 || ended != 2 {
		t.Errorf("tool events: %d started, %d ended; want 2 each", started, ended)
	}
}

func TestAgentToolsRunConcurrently(t *testing.T) {
	data := &stubData{slow: 150 * time.Millisecond}
	calls := make([]chat.ToolCall, 4)
	for i := range calls {
		calls[i] = call(string(rune('a'+i)), "list_sessions", `{"since":null,"until":null,"limit":null}`)
	}
	model := chat.NewScripted(chat.CallTools(0, calls...), chat.Say("done", 0))

	start := time.Now()
	if _, err := newAgent(model, data, nil).Answer(context.Background(), uuid.New(), nil, "q", func(chat.Event) {}); err != nil {
		t.Fatal(err)
	}
	// One after another would take 600ms.
	if took := time.Since(start); took > 400*time.Millisecond {
		t.Errorf("four 150ms tools took %v; they did not run concurrently", took)
	}
}

func TestAgentLastStepHasNoTools(t *testing.T) {
	again := call("x", "list_sessions", `{"since":null,"until":null,"limit":null}`)
	tests := []struct {
		name   string
		limits func(*chat.Limits)
		steps  int
	}{
		// No cost limit here, so only the step limit can stop the loop.
		{"step limit", func(l *chat.Limits) { l.MaxSteps, l.MaxAnswerCostUSD = 3, 0 }, 3},
		// 0.03 per call against 0.05: after two calls 0.06 is spent, so the
		// third is the last.
		{"cost limit", func(l *chat.Limits) { l.MaxSteps, l.MaxAnswerCostUSD = 10, 0.05 }, 3},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// A model that would call tools forever.
			model := chat.NewScripted(
				chat.CallTools(0.03, again), chat.CallTools(0.03, again), chat.CallTools(0.03, again),
				chat.CallTools(0.03, again), chat.CallTools(0.03, again), chat.CallTools(0.03, again),
			)
			turn, err := newAgent(model, &stubData{}, tc.limits).Answer(context.Background(), uuid.New(), nil, "q", func(chat.Event) {})
			if err != nil {
				t.Fatal(err)
			}
			reqs := model.Requests()
			if len(reqs) != tc.steps {
				t.Fatalf("%d model calls, want %d", len(reqs), tc.steps)
			}
			if len(reqs[tc.steps-1].Tools) != 0 {
				t.Error("the last call was offered tools")
			}
			// It asked for tools anyway: those calls are dropped, and the
			// athlete still gets an answer.
			final := turn[len(turn)-1]
			if final.Role != chat.RoleAssistant || len(final.ToolCalls) != 0 || final.Text == "" {
				t.Errorf("final message = %+v, want text without tool calls", final)
			}
		})
	}
}

func TestAgentToolErrors(t *testing.T) {
	data := &stubData{fail: errors.New("connection reset by peer at 10.0.0.7")}
	model := chat.NewScripted(
		chat.CallTools(0,
			call("a", "drop_tables", `{}`),
			call("b", "list_sessions", `{"since":null,"until":null,"limit":null}`)),
		chat.Say("Sorry, I could not look that up.", 0),
	)
	var ev events
	turn, err := newAgent(model, data, nil).Answer(context.Background(), uuid.New(), nil, "q", ev.emit)
	if err != nil {
		t.Fatal(err)
	}
	// The model's own mistake is explained to it...
	if !strings.Contains(turn[2].Text, `unknown tool \"drop_tables\"`) {
		t.Errorf("unknown tool result = %s", turn[2].Text)
	}
	// ...our failure is not: no internal details reach the conversation.
	if strings.Contains(turn[3].Text, "10.0.0.7") || !strings.Contains(turn[3].Text, "the tool failed") {
		t.Errorf("internal failure result = %s", turn[3].Text)
	}
	for _, e := range ev.list {
		if strings.Contains(e.Error, "10.0.0.7") {
			t.Errorf("event leaks the internal error: %+v", e)
		}
	}
}

func TestAgentToolTimeout(t *testing.T) {
	data := &stubData{slow: time.Hour}
	model := chat.NewScripted(
		chat.CallTools(0, call("a", "list_sessions", `{"since":null,"until":null,"limit":null}`)),
		chat.Say("done", 0),
	)
	turn, err := newAgent(model, data, nil).Answer(context.Background(), uuid.New(), nil, "q", func(chat.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(turn[2].Text, "the tool failed") {
		t.Errorf("timed-out tool result = %s", turn[2].Text)
	}
}

func TestAgentModelFailureKeepsCompletedWork(t *testing.T) {
	boom := errors.New("provider unavailable")
	model := chat.NewScripted(
		chat.CallTools(0.002, call("a", "list_sessions", `{"since":null,"until":null,"limit":null}`)),
		chat.Reply{Err: boom},
	)
	turn, err := newAgent(model, &stubData{}, nil).Answer(context.Background(), uuid.New(), nil, "q", func(chat.Event) {})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v, want %v", err, boom)
	}
	// The first call was paid for and its tool answered: both are kept, and
	// the transcript is still valid to send again.
	if got := roles(turn); got != "user,assistant,tool" {
		t.Errorf("turn roles = %s, want user,assistant,tool", got)
	}
}

func TestAgentStepTimeout(t *testing.T) {
	model := chat.NewScripted(chat.Reply{Hang: true})
	agent := newAgent(model, &stubData{}, func(l *chat.Limits) { l.StepTimeout = 50 * time.Millisecond })
	_, err := agent.Answer(context.Background(), uuid.New(), nil, "q", func(chat.Event) {})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want a deadline error", err)
	}
}

func TestAgentRefusesFullConversation(t *testing.T) {
	history := []chat.Message{
		{Role: chat.RoleUser, Text: "q"},
		{Role: chat.RoleAssistant, Text: "a", Call: &chat.Call{InputTokens: 70_000}},
	}
	model := chat.NewScripted()
	_, err := newAgent(model, &stubData{}, nil).Answer(context.Background(), uuid.New(), history, "more", func(chat.Event) {})
	if !errors.Is(err, chat.ErrConversationFull) {
		t.Fatalf("err = %v, want ErrConversationFull", err)
	}
	if n := len(model.Requests()); n != 0 {
		t.Errorf("%d model calls for a full conversation, want 0", n)
	}
}

func TestAgentTracesStepsAndTools(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(noop.NewTracerProvider()) })

	model := chat.NewScripted(
		chat.CallTools(0.001, call("a", "list_sessions", `{"since":null,"until":null,"limit":null}`)),
		chat.Say("You hit 40 shots.", 0.002),
	)
	var ev events
	if _, err := newAgent(model, &stubData{}, nil).Answer(context.Background(), uuid.New(), nil, "sessions?", ev.emit); err != nil {
		t.Fatal(err)
	}

	byName := map[string][]sdktrace.ReadOnlySpan{}
	for _, s := range rec.Ended() {
		byName[s.Name()] = append(byName[s.Name()], s)
	}
	answer, steps, tools := byName["chat answer"], byName["chat model step"], byName["execute_tool list_sessions"]
	if len(answer) != 1 || len(steps) != 2 || len(tools) != 1 {
		t.Fatalf("spans: %d answer, %d steps, %d tools; want 1, 2, 1", len(answer), len(steps), len(tools))
	}
	// Steps and tools hang under the answer, so a trace shows where the
	// time of one answer went.
	for _, s := range append(steps, tools...) {
		if s.Parent().SpanID() != answer[0].SpanContext().SpanID() {
			t.Errorf("%s is not a child of the answer span", s.Name())
		}
	}
	if got := attr(steps[1], "gen_ai.usage.cost_usd").AsFloat64(); math.Abs(got-0.002) > 1e-9 {
		t.Errorf("second step cost = %v, want 0.002", got)
	}
	if got := attr(answer[0], "gen_ai.usage.cost_usd").AsFloat64(); math.Abs(got-0.003) > 1e-9 {
		t.Errorf("answer cost = %v, want 0.003", got)
	}
}

func attr(s sdktrace.ReadOnlySpan, key string) attribute.Value {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value
		}
	}
	return attribute.Value{}
}
