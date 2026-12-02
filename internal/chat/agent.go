package chat

import (
	"context"
	_ "embed" // for go:embed
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// tracer is looked up on each use rather than kept in a variable: a
// tracer taken from the global provider stays tied to the first provider
// ever installed, so tests that install their own would miss spans.
func tracer() trace.Tracer {
	return otel.Tracer("github.com/berkegenckaya/shotline/internal/chat")
}

// PromptVersion names the system prompt. Like the coaching summary's, a
// change is a new file and a new version.
const PromptVersion = "chat-v3"

//go:embed prompts/v3.md
var systemPrompt string

// Model is one call to a language model: it reads the conversation and
// replies with text, tool calls or both. Text is passed to onText as it is
// written, so it can be streamed; the full reply is returned at the end
// with Call set.
type Model interface {
	Step(ctx context.Context, req Request, onText func(string)) (Message, error)
}

// Request is what one model call sees.
type Request struct {
	System   string
	Messages []Message
	// Tools the model may call. Empty means it has to answer in text.
	Tools []ToolSpec
}

// Limits bound one answer and one conversation.
type Limits struct {
	// MaxSteps is the most model calls per answer. The last one is made
	// without tools, so the model has to answer with what it has.
	MaxSteps int
	// MaxAnswerCostUSD makes the next call the last once an answer has
	// cost this much. That call still runs, so the limit can be exceeded
	// by one call; it bounds runaway loops, not single requests. Zero
	// means no limit, as when prices are not configured.
	MaxAnswerCostUSD float64
	// MaxContextTokens closes a conversation whose last call read more
	// input tokens than this; the athlete starts a new one.
	MaxContextTokens int64
	StepTimeout      time.Duration // per model call
	ToolTimeout      time.Duration // per tool call
}

// DefaultLimits suit a small, cheap model answering questions about a
// few months of practice.
func DefaultLimits() Limits {
	return Limits{
		MaxSteps:         6,
		MaxAnswerCostUSD: 0.05,
		MaxContextTokens: 60_000,
		StepTimeout:      90 * time.Second,
		ToolTimeout:      10 * time.Second,
	}
}

// ErrConversationFull means the conversation is too long to send again.
var ErrConversationFull = errors.New("conversation is full; start a new one")

// EventKind tells what an Event reports.
type EventKind string

// Events streamed while an answer is being written.
const (
	EventText      EventKind = "text"       // a piece of the reply
	EventToolStart EventKind = "tool_start" // a tool call is starting
	EventToolEnd   EventKind = "tool_end"   // a tool call finished; Error set if it failed
)

// Event is progress on an answer, for showing it live.
type Event struct {
	Kind EventKind `json:"kind"`
	Text string    `json:"text,omitempty"`
	// ID ties a tool_end to its tool_start; the same tool can run twice
	// at once with different arguments.
	ID   string          `json:"id,omitempty"`
	Tool string          `json:"tool,omitempty"`
	Args json.RawMessage `json:"args,omitempty"`
	// Summary is what a finished tool found, in a few words ("3 sessions").
	Summary string `json:"summary,omitempty"`
	// View is what it found, for drawing (tool_end only).
	View  *View  `json:"view,omitempty"`
	Error string `json:"error,omitempty"`
}

// Agent answers an athlete's questions with a Model and Tools.
type Agent struct {
	model  Model
	tools  *Tools
	limits Limits
	log    *slog.Logger
	now    func() time.Time
}

// NewAgent returns an Agent.
func NewAgent(model Model, tools *Tools, limits Limits, log *slog.Logger) *Agent {
	return &Agent{model: model, tools: tools, limits: limits, log: log, now: time.Now}
}

// fallback replaces a reply that is empty, or that still asks for tools
// when none are left to call.
const fallback = "I could not finish looking into that. Try asking about one club or one session."

// Answer runs the loop for one question: call the model; if it asks for
// tools, run them and call it again with the results; stop when it
// replies in text only, or when the limits say so.
//
// The returned messages start with the question and are always a valid
// transcript to send again, even with an error: every tool call has its
// result, and a failed model call adds nothing. The caller stores them
// either way, so the cost of completed calls is never lost.
func (a *Agent) Answer(ctx context.Context, athleteID uuid.UUID, history []Message, question string, emit func(Event)) (_ []Message, err error) {
	// One span per answer; the model steps and tool calls are its children.
	ctx, span := tracer().Start(ctx, "chat answer",
		trace.WithAttributes(attribute.String("chat.prompt_version", PromptVersion)))
	defer func() { endSpan(span, err) }()

	if n := lastInputTokens(history); a.limits.MaxContextTokens > 0 && n > a.limits.MaxContextTokens {
		return nil, ErrConversationFull
	}

	turn := []Message{{Role: RoleUser, Text: question}}
	system := fmt.Sprintf("%s\nToday is %s (UTC).\n", systemPrompt, a.now().UTC().Format("Monday, 2 January 2006"))
	var spent float64

	for step := 1; ; step++ {
		last := step >= a.limits.MaxSteps ||
			(a.limits.MaxAnswerCostUSD > 0 && spent >= a.limits.MaxAnswerCostUSD)
		req := Request{System: system, Messages: concat(history, turn)}
		if !last {
			req.Tools = a.tools.Specs()
		}

		reply, err := a.step(ctx, step, req, emit)
		if err != nil {
			return turn, fmt.Errorf("model step %d: %w", step, err)
		}
		reply.Role = RoleAssistant
		if last && len(reply.ToolCalls) > 0 {
			// Asked for tools it was not offered: nothing can answer them,
			// and an unanswered call would break the transcript.
			a.log.WarnContext(ctx, "model called tools on its last step", "calls", len(reply.ToolCalls))
			reply.ToolCalls = nil
		}
		if reply.Text == "" && len(reply.ToolCalls) == 0 {
			reply.Text = fallback
			emit(Event{Kind: EventText, Text: fallback})
		}
		if reply.Call != nil {
			spent += reply.Call.CostUSD
		}
		span.SetAttributes(attribute.Int("chat.steps", step), attribute.Float64("gen_ai.usage.cost_usd", spent))
		turn = append(turn, reply)

		if len(reply.ToolCalls) == 0 {
			return turn, nil
		}
		turn = append(turn, a.runTools(ctx, athleteID, reply.ToolCalls, emit)...)
	}
}

// step makes one model call in its own span, carrying the tokens and
// cost it used: in a trace of a slow answer, the model is usually why.
func (a *Agent) step(ctx context.Context, n int, req Request, emit func(Event)) (_ Message, err error) {
	ctx, span := tracer().Start(ctx, "chat model step",
		trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(
			attribute.String("gen_ai.operation.name", "chat"),
			attribute.Int("chat.step", n),
			attribute.Int("chat.tools_offered", len(req.Tools)),
		))
	defer func() { endSpan(span, err) }()

	ctx, cancel := context.WithTimeout(ctx, a.limits.StepTimeout)
	defer cancel()
	reply, err := a.model.Step(ctx, req, func(s string) { emit(Event{Kind: EventText, Text: s}) })
	if c := reply.Call; c != nil {
		span.SetAttributes(
			attribute.String("gen_ai.response.model", c.Model),
			attribute.Int64("gen_ai.usage.input_tokens", c.InputTokens),
			attribute.Int64("gen_ai.usage.output_tokens", c.OutputTokens),
			attribute.Float64("gen_ai.usage.cost_usd", c.CostUSD),
		)
	}
	span.SetAttributes(attribute.Int("chat.tool_calls", len(reply.ToolCalls)))
	return reply, err
}

// endSpan records err on span, if any, and ends it.
func endSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// runTools runs the calls of one reply concurrently and returns their
// results in the order they were asked for. Every call gets a result, an
// error included, so the transcript stays valid.
func (a *Agent) runTools(ctx context.Context, athleteID uuid.UUID, calls []ToolCall, emit func(Event)) []Message {
	// emit is called from several goroutines; the caller's function does
	// not have to be safe for that, so calls to it are serialised here.
	var mu sync.Mutex
	safeEmit := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		emit(e)
	}
	for _, c := range calls {
		safeEmit(Event{Kind: EventToolStart, ID: c.ID, Tool: c.Name, Args: c.Args})
	}

	results := make([]Message, len(calls))
	var wg sync.WaitGroup
	for i, c := range calls {
		// Each goroutine writes only its own index, so results needs no lock.
		wg.Go(func() {
			toolCtx, span := tracer().Start(ctx, "execute_tool "+c.Name,
				trace.WithAttributes(
					attribute.String("gen_ai.operation.name", "execute_tool"),
					attribute.String("gen_ai.tool.name", c.Name),
					attribute.String("gen_ai.tool.call.id", c.ID),
				))
			toolCtx, cancel := context.WithTimeout(toolCtx, a.limits.ToolTimeout)
			defer cancel()
			out, err := a.tools.Run(toolCtx, athleteID, c)
			endSpan(span, err)
			end := Event{Kind: EventToolEnd, ID: c.ID, Tool: c.Name}
			if err != nil {
				out, end.Error = a.toolFailure(ctx, c, err)
			} else {
				end.Summary, end.View = Summarize(c.Name, out), ViewOf(c.Name, out)
			}
			results[i] = Message{Role: RoleTool, ToolCallID: c.ID, Text: out}
			safeEmit(end)
		})
	}
	wg.Wait()
	return results
}

// toolFailure returns what the model and the client are told about a
// failed call. The model sees its own mistakes, so it can correct them;
// our failures are logged and described only generically.
func (a *Agent) toolFailure(ctx context.Context, c ToolCall, err error) (forModel, forClient string) {
	msg := "the tool failed; answer without it or try again later"
	var te *ToolError
	if errors.As(err, &te) {
		msg = te.Msg
	} else {
		a.log.ErrorContext(ctx, "chat tool failed", "tool", c.Name, "err", err)
	}
	b, _ := json.Marshal(map[string]string{"error": msg})
	return string(b), msg
}

// lastInputTokens is how much context the latest model call read: the
// best estimate of what the next one will.
func lastInputTokens(history []Message) int64 {
	for i := len(history) - 1; i >= 0; i-- {
		if c := history[i].Call; c != nil {
			return c.InputTokens
		}
	}
	return 0
}

// concat returns a new slice, so appending to it never writes into the
// backing array of history, which belongs to the caller.
func concat(history, turn []Message) []Message {
	out := make([]Message, 0, len(history)+len(turn))
	return append(append(out, history...), turn...)
}
