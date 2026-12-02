// Package demo serves the public front door of a hosted deployment: a
// landing page at / and a /demo link that always opens the demo session.
//
// Watch and chat tokens live for an hour, so a link pasted into a README
// or a message would stop working. /demo mints fresh ones on every visit
// instead, for one session that the operator chose (DEMO_ATHLETE_ID and
// DEMO_SESSION_ID). Only that session and that athlete's chat are opened
// to the public; the chat's daily limits cap what visitors can spend.
package demo

import (
	"context"
	_ "embed" // for go:embed
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
)

//go:embed web/index.html
var indexPage []byte

// SessionChecker reports whether a session belongs to an athlete;
// *stats.Service implements it, tests use a fake.
type SessionChecker interface {
	CheckSession(ctx context.Context, athleteID, sessionID uuid.UUID) error
}

// Session is the demo session the public may open.
type Session struct {
	AthleteID uuid.UUID
	SessionID uuid.UUID
}

// SessionFromEnv reads DEMO_ATHLETE_ID and DEMO_SESSION_ID. ok is false
// when neither is set: the deployment has no demo. Setting only one, or
// an invalid id, is an error.
func SessionFromEnv() (s Session, ok bool, err error) {
	a, sid := os.Getenv("DEMO_ATHLETE_ID"), os.Getenv("DEMO_SESSION_ID")
	if a == "" && sid == "" {
		return Session{}, false, nil
	}
	if s.AthleteID, err = uuid.Parse(a); err != nil {
		return Session{}, false, errors.New("DEMO_ATHLETE_ID: want a UUID")
	}
	if s.SessionID, err = uuid.Parse(sid); err != nil {
		return Session{}, false, errors.New("DEMO_SESSION_ID: want a UUID")
	}
	return s, true, nil
}

// Handler serves the landing page and the demo link.
type Handler struct {
	stats   SessionChecker
	watch   *auth.Tokens
	chat    *auth.Tokens
	session *Session // nil: no demo configured
	log     *slog.Logger
}

// NewHandler returns a Handler. session may be nil.
func NewHandler(st SessionChecker, watch, chat *auth.Tokens, session *Session, log *slog.Logger) *Handler {
	return &Handler{stats: st, watch: watch, chat: chat, session: session, log: log}
}

// Register mounts GET / (exactly, not every path) and GET /demo.
func (h *Handler) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", h.index)
	mux.HandleFunc("GET /demo", h.open)
}

func (h *Handler) index(w http.ResponseWriter, _ *http.Request) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "public, max-age=300")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	_, _ = w.Write(indexPage)
}

// open redirects to the demo session's watch page with fresh tokens. The
// chat token rides in the fragment, as everywhere else: browsers never
// send the fragment to a server, so it stays out of logs.
func (h *Handler) open(w http.ResponseWriter, r *http.Request) {
	if h.session == nil {
		httpx.Error(w, r, http.StatusNotFound, "this deployment has no demo session")
		return
	}
	s := *h.session
	if err := h.stats.CheckSession(r.Context(), s.AthleteID, s.SessionID); err != nil {
		// A misconfigured demo is the operator's mistake, not the visitor's.
		h.log.ErrorContext(r.Context(), "demo session unavailable", "session_id", s.SessionID, "err", err)
		httpx.Error(w, r, http.StatusServiceUnavailable, "the demo session is not available right now")
		return
	}
	watchToken, _ := h.watch.Issue(s.SessionID)
	chatToken, _ := h.chat.Issue(s.AthleteID)
	target := "/watch/" + s.SessionID.String() + "?token=" + url.QueryEscape(watchToken) + "#chat=" + url.QueryEscape(chatToken)

	w.Header().Set("Cache-Control", "no-store") // every visit gets its own tokens
	w.Header().Set("Referrer-Policy", "no-referrer")
	http.Redirect(w, r, target, http.StatusSeeOther)
}
