package stats

import (
	"errors"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/platform/httpx"
)

// Handler exposes Service over HTTP.
type Handler struct {
	svc *Service
	log *slog.Logger
}

// NewHandler returns a Handler.
func NewHandler(svc *Service, log *slog.Logger) *Handler {
	return &Handler{svc: svc, log: log}
}

// Register mounts the read routes on mux. Callers authenticate with their
// device key and only see their own athlete's data.
func (h *Handler) Register(mux *http.ServeMux, finder auth.DeviceFinder) {
	authed := auth.Middleware(finder)
	mux.Handle("GET /v1/sessions/{id}/shots", authed(http.HandlerFunc(h.listShots)))
	mux.Handle("GET /v1/athletes/{id}/stats", authed(http.HandlerFunc(h.clubStats)))
	mux.Handle("GET /v1/sessions/{id}/summary", authed(http.HandlerFunc(h.coaching)))
}

func (h *Handler) coaching(w http.ResponseWriter, r *http.Request) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return
	}
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}
	c, err := h.svc.Coaching(r.Context(), dev.AthleteID, sessionID)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		httpx.Error(w, r, http.StatusNotFound, err.Error())
	case err != nil:
		h.log.ErrorContext(r.Context(), "coaching failed", "err", err,
			"request_id", httpx.RequestID(r.Context()))
		httpx.Error(w, r, http.StatusInternalServerError, "internal error")
	default:
		httpx.WriteJSON(w, http.StatusOK, c)
	}
}

func (h *Handler) listShots(w http.ResponseWriter, r *http.Request) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return
	}
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, ErrSessionNotFound.Error())
		return
	}

	limit := DefaultPageSize
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > MaxPageSize {
			httpx.Error(w, r, http.StatusBadRequest, "limit must be an integer between 1 and "+strconv.Itoa(MaxPageSize))
			return
		}
		limit = n
	}

	page, err := h.svc.ListShots(r.Context(), dev.AthleteID, sessionID, r.URL.Query().Get("cursor"), limit)
	switch {
	case errors.Is(err, ErrSessionNotFound):
		httpx.Error(w, r, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrBadCursor):
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
	case err != nil:
		h.log.ErrorContext(r.Context(), "list shots failed", "err", err,
			"request_id", httpx.RequestID(r.Context()))
		httpx.Error(w, r, http.StatusInternalServerError, "internal error")
	default:
		httpx.WriteJSON(w, http.StatusOK, page)
	}
}

func (h *Handler) clubStats(w http.ResponseWriter, r *http.Request) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return
	}
	// A device key belongs to one athlete; anyone else's id looks missing.
	athleteID, err := uuid.Parse(r.PathValue("id"))
	if err != nil || athleteID != dev.AthleteID {
		httpx.Error(w, r, http.StatusNotFound, "athlete not found")
		return
	}

	clubs, err := h.svc.ClubStats(r.Context(), athleteID, ClubFilter{Club: r.URL.Query().Get("club")})
	if err != nil {
		h.log.ErrorContext(r.Context(), "club stats failed", "err", err,
			"request_id", httpx.RequestID(r.Context()))
		httpx.Error(w, r, http.StatusInternalServerError, "internal error")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"athlete_id": athleteID, "clubs": clubs})
}
