package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
)

// MaxQuestionChars bounds one question; it is a chat, not a document.
const MaxQuestionChars = 1000

// DailyLimits bound what one athlete can ask in a UTC day, across all
// their conversations. Zero means no limit.
type DailyLimits struct {
	Questions int
	CostUSD   float64
}

// Handler serves the coach chat over HTTP.
//
// A device key gets a chat token; the browser then uses only the token.
// Chat requests are made with fetch, not EventSource, so the token travels
// in the Authorization header and never in a URL.
type Handler struct {
	agent  *Agent
	store  *Store
	tokens *auth.Tokens
	daily  DailyLimits
	log    *slog.Logger
	now    func() time.Time
}

// NewHandler returns a Handler. tokens must be issued for auth.PurposeChat.
func NewHandler(agent *Agent, store *Store, tokens *auth.Tokens, daily DailyLimits, log *slog.Logger) *Handler {
	return &Handler{agent: agent, store: store, tokens: tokens, daily: daily, log: log, now: time.Now}
}

// Register mounts the chat routes.
func (h *Handler) Register(mux *http.ServeMux, finder auth.DeviceFinder) {
	mux.Handle("POST /v1/chat/token", auth.Middleware(finder)(http.HandlerFunc(h.issueToken)))
	mux.HandleFunc("POST /v1/chat/conversations", h.withAthlete(h.create))
	mux.HandleFunc("GET /v1/chat/conversations/{id}", h.withAthlete(h.history))
	mux.HandleFunc("POST /v1/chat/conversations/{id}/messages", h.withAthlete(h.ask))
}

func (h *Handler) issueToken(w http.ResponseWriter, r *http.Request) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return
	}
	token, exp := h.tokens.Issue(dev.AthleteID)
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"token": token, "expires_at": exp})
}

// withAthlete verifies the chat token and passes on the athlete it names.
// That athlete is the only one the request can read: it is what the tools
// are given, whatever the model asks for.
func (h *Handler) withAthlete(next func(http.ResponseWriter, *http.Request, uuid.UUID)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		athlete, err := h.tokens.Verify(token)
		if err != nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="shotline-chat"`)
			httpx.Error(w, r, http.StatusUnauthorized, auth.ErrBadToken.Error())
			return
		}
		next(w, r, athlete)
	}
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, athlete uuid.UUID) {
	id, err := h.store.Create(r.Context(), athlete)
	if err != nil {
		h.internal(w, r, "create conversation", err)
		return
	}
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{"id": id})
}

// visible is a message as the chat page shows it: what was said, and
// which tools a reply used with what they found. Tool results themselves
// stay on the server.
type visible struct {
	Role  Role          `json:"role"`
	Text  string        `json:"text,omitempty"`
	Tools []visibleTool `json:"tools,omitempty"`
}

type visibleTool struct {
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args,omitempty"`
	Summary string          `json:"summary,omitempty"`
	View    *View           `json:"view,omitempty"`
	Failed  bool            `json:"failed,omitempty"`
}

func (h *Handler) history(w http.ResponseWriter, r *http.Request, athlete uuid.UUID) {
	conv, ok := h.conversation(w, r)
	if !ok {
		return
	}
	msgs, err := h.store.Load(r.Context(), athlete, conv)
	if errors.Is(err, ErrConversationNotFound) {
		httpx.Error(w, r, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		h.internal(w, r, "load conversation", err)
		return
	}
	results := map[string]string{} // tool call id -> result
	for _, m := range msgs {
		if m.Role == RoleTool {
			results[m.ToolCallID] = m.Text
		}
	}
	out := make([]visible, 0, len(msgs))
	for _, m := range msgs {
		if m.Role == RoleTool {
			continue
		}
		v := visible{Role: m.Role, Text: m.Text}
		for _, c := range m.ToolCalls {
			res := results[c.ID]
			v.Tools = append(v.Tools, visibleTool{
				Name: c.Name, Args: c.Args, Summary: Summarize(c.Name, res), View: ViewOf(c.Name, res),
				Failed: strings.HasPrefix(res, `{"error"`),
			})
		}
		out = append(out, v)
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"id": conv, "messages": out})
}

// ask answers one question as a stream of Server-Sent Events:
//
//	text        {"text": "..."}               a piece of the reply
//	tool_start  {"tool": "...", "args": {...}} a tool call is starting
//	tool_end    {"tool": "...", "error": "..."} it finished (error if it failed)
//	done        {"text": "..."}               the full reply; the stream ends
//	error       {"error": "..."}              no reply; the stream ends
//
// Problems found before the stream starts (bad token, unknown
// conversation, daily limit) are ordinary JSON errors with a status code.
func (h *Handler) ask(w http.ResponseWriter, r *http.Request, athlete uuid.UUID) {
	conv, ok := h.conversation(w, r)
	if !ok {
		return
	}
	var body struct {
		Text string `json:"text"`
	}
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	question := strings.TrimSpace(body.Text)
	if question == "" || utf8.RuneCountInString(question) > MaxQuestionChars {
		httpx.Error(w, r, http.StatusBadRequest, fmt.Sprintf("text must be 1 to %d characters", MaxQuestionChars))
		return
	}

	ctx := r.Context()
	history, err := h.store.Load(ctx, athlete, conv)
	if errors.Is(err, ErrConversationNotFound) {
		httpx.Error(w, r, http.StatusNotFound, err.Error())
		return
	}
	if err != nil {
		h.internal(w, r, "load conversation", err)
		return
	}
	if msg, err := h.overDailyLimit(ctx, athlete); err != nil {
		h.internal(w, r, "chat usage", err)
		return
	} else if msg != "" {
		httpx.Error(w, r, http.StatusTooManyRequests, msg)
		return
	}

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// Once the client is gone, writes fail; the answer carries on to its
	// next check of ctx, and whatever it completed is still stored below.
	send := func(event string, data any) {
		if writeEvent(w, event, data) == nil {
			_ = rc.Flush()
		}
	}

	turn, answerErr := h.agent.Answer(ctx, athlete, history, question, func(e Event) {
		send(string(e.Kind), e)
	})

	// Store even when the answer failed or the client left: the completed
	// calls were paid for and count towards the daily limit. The request's
	// context may be cancelled by now, so the write gets its own deadline.
	if len(turn) > 0 {
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := h.store.Append(saveCtx, conv, len(history), turn)
		cancel()
		if err != nil && answerErr == nil {
			answerErr = err
		}
		if err != nil && !errors.Is(err, ErrConflict) {
			h.log.ErrorContext(ctx, "store chat turn failed", "conversation_id", conv, "err", err)
		}
	}

	switch {
	case answerErr == nil:
		send("done", map[string]string{"text": turn[len(turn)-1].Text})
	case errors.Is(answerErr, ErrConversationFull), errors.Is(answerErr, ErrConflict):
		send("error", map[string]string{"error": answerErr.Error()})
	default:
		if ctx.Err() == nil {
			h.log.ErrorContext(ctx, "chat answer failed", "conversation_id", conv, "err", answerErr)
		}
		send("error", map[string]string{"error": "the coach could not answer; please try again"})
	}
}

// overDailyLimit returns why athlete cannot ask more today, or "".
func (h *Handler) overDailyLimit(ctx context.Context, athlete uuid.UUID) (string, error) {
	if h.daily == (DailyLimits{}) {
		return "", nil
	}
	now := h.now().UTC()
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	u, err := h.store.UsageSince(ctx, athlete, midnight)
	if err != nil {
		return "", err
	}
	if (h.daily.Questions > 0 && u.Questions >= h.daily.Questions) ||
		(h.daily.CostUSD > 0 && u.CostUSD >= h.daily.CostUSD) {
		return "daily chat limit reached; it resets at 00:00 UTC", nil
	}
	return "", nil
}

func (h *Handler) conversation(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, ErrConversationNotFound.Error())
		return uuid.Nil, false
	}
	return id, true
}

func (h *Handler) internal(w http.ResponseWriter, r *http.Request, what string, err error) {
	h.log.ErrorContext(r.Context(), what+" failed", "err", err, "request_id", httpx.RequestID(r.Context()))
	httpx.Error(w, r, http.StatusInternalServerError, "internal error")
}

// writeEvent writes one SSE event. JSON never contains a raw newline, so
// the data fits on the single "data:" line the format requires.
func writeEvent(w io.Writer, event string, data any) error {
	b, err := json.Marshal(data)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
	return err
}
