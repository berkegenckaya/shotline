package live

import (
	"context"
	_ "embed" // for go:embed
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/events"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// Handler serves live session views over Server-Sent Events.
type Handler struct {
	hub    *Hub
	stats  *stats.Service
	tokens *auth.Tokens
	log    *slog.Logger

	// done is closed when the server shuts down. http.Server.Shutdown waits
	// for in-flight requests, and a live stream never finishes on its own,
	// so streams must end themselves or every deploy would hang until the
	// shutdown timeout.
	done <-chan struct{}

	// Heartbeat is how often an idle stream sends a comment line, so
	// proxies and load balancers do not cut it, and dead clients are noticed.
	Heartbeat time.Duration
}

// NewHandler returns a Handler. done is closed on server shutdown.
func NewHandler(hub *Hub, st *stats.Service, tokens *auth.Tokens, log *slog.Logger, done <-chan struct{}) *Handler {
	return &Handler{hub: hub, stats: st, tokens: tokens, log: log, done: done, Heartbeat: 15 * time.Second}
}

// watchPage is a single dependency-free page that renders a live session.
// It is compiled into the binary, so there is no separate frontend to deploy.
//
//go:embed web/watch.html
var watchPage []byte

// Register mounts the live routes. Issuing a watch token needs a device
// key; watching needs only the token.
func (h *Handler) Register(mux *http.ServeMux, finder auth.DeviceFinder) {
	mux.Handle("POST /v1/sessions/{id}/watch-token", auth.Middleware(finder)(http.HandlerFunc(h.issueToken)))
	mux.HandleFunc("GET /v1/sessions/{id}/live", h.stream)
	mux.HandleFunc("GET /watch/{id}", h.page)
}

// page serves the watch page; it reads the session id from the path and
// the token from the query string itself.
func (h *Handler) page(w http.ResponseWriter, _ *http.Request) {
	hd := w.Header()
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Cache-Control", "no-cache")
	// The token is in the URL: never send it on in a Referer header.
	hd.Set("Referrer-Policy", "no-referrer")
	// The page loads nothing from anywhere else and only talks to us.
	hd.Set("Content-Security-Policy",
		"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'none'")
	_, _ = w.Write(watchPage)
}

func (h *Handler) issueToken(w http.ResponseWriter, r *http.Request) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return
	}
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, stats.ErrSessionNotFound.Error())
		return
	}
	switch err := h.stats.CheckSession(r.Context(), dev.AthleteID, sessionID); {
	case errors.Is(err, stats.ErrSessionNotFound):
		httpx.Error(w, r, http.StatusNotFound, err.Error())
		return
	case err != nil:
		h.log.ErrorContext(r.Context(), "issue watch token failed", "err", err)
		httpx.Error(w, r, http.StatusInternalServerError, "internal error")
		return
	}
	token, exp := h.tokens.Issue(sessionID)
	httpx.WriteJSON(w, http.StatusCreated, map[string]any{
		"token":      token,
		"expires_at": exp,
		"stream_url": "/v1/sessions/" + sessionID.String() + "/live?token=" + token,
		"watch_url":  "/watch/" + sessionID.String() + "?token=" + token,
	})
}

// stream sends every shot of the session, then each shot as it is
// processed. Events are "shot" (a full shot, to be upserted by id: the
// same shot can arrive twice) and "ready" (catch-up is complete).
//
// On every (re)connect the client gets the whole session again instead of
// resuming from Last-Event-ID. Shots are processed out of seq order now
// and then (a retry, a replay from the dead-letter queue), so "everything
// after seq N" could miss a late metric; a session is at most a few
// hundred small shots, so resending it is cheap and always correct.
func (h *Handler) stream(w http.ResponseWriter, r *http.Request) {
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, stats.ErrSessionNotFound.Error())
		return
	}
	granted, err := h.tokens.Verify(r.URL.Query().Get("token"))
	if err != nil || granted != sessionID {
		httpx.Error(w, r, http.StatusUnauthorized, auth.ErrBadToken.Error())
		return
	}

	// Subscribe before reading the catch-up: a shot processed in between
	// then arrives twice (harmless) instead of not at all.
	sub := h.hub.Subscribe(sessionID)
	defer sub.Close()

	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no") // ask proxies not to buffer the stream
	w.WriteHeader(http.StatusOK)

	ctx := r.Context()
	send := func(event string, data any) error {
		if err := writeEvent(w, event, data); err != nil {
			return err
		}
		return rc.Flush() // without Flush the bytes sit in a buffer, not on the wire
	}

	// Ask EventSource to wait 2s before reconnecting after a drop.
	if _, err := io.WriteString(w, "retry: 2000\n\n"); err != nil {
		return
	}
	if err := h.catchUp(ctx, sessionID, send); err != nil {
		if ctx.Err() == nil {
			h.log.ErrorContext(ctx, "live catch-up failed", "session_id", sessionID, "err", err)
		}
		return
	}

	heartbeat := time.NewTicker(h.Heartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case <-ctx.Done(): // client went away
			return
		case <-h.done: // server shutting down; the client will reconnect elsewhere
			return
		case ev, open := <-sub.C:
			if !open {
				return // dropped as too slow; the client reconnects and catches up
			}
			if ev.Channel == events.SessionSummaryChannel {
				c, err := h.stats.SessionCoaching(ctx, sessionID)
				if err != nil {
					h.log.WarnContext(ctx, "live summary lookup failed", "session_id", sessionID, "err", err)
					continue
				}
				if send("summary", c) != nil {
					return
				}
				continue
			}
			shot, err := h.stats.SessionShot(ctx, sessionID, ev.ShotID)
			if err != nil {
				h.log.WarnContext(ctx, "live shot lookup failed", "shot_id", ev.ShotID, "err", err)
				continue
			}
			if send("shot", shot) != nil {
				return
			}
		case <-heartbeat.C:
			// Lines starting with ':' are comments; EventSource ignores them.
			if _, err := io.WriteString(w, ": ping\n\n"); err != nil || rc.Flush() != nil {
				return
			}
		}
	}
}

func (h *Handler) catchUp(ctx context.Context, sessionID uuid.UUID, send func(string, any) error) error {
	cursor, sent := "", 0
	for {
		page, err := h.stats.ListSessionShots(ctx, sessionID, cursor, stats.MaxPageSize)
		if err != nil {
			return err
		}
		for _, shot := range page.Shots {
			if err := send("shot", shot); err != nil {
				return err
			}
			sent++
		}
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	// A closed session may already have its summary.
	c, err := h.stats.SessionCoaching(ctx, sessionID)
	if err != nil {
		return err
	}
	if c.Status != "pending" {
		if err := send("summary", c); err != nil {
			return err
		}
	}
	return send("ready", map[string]int{"shots": sent})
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
