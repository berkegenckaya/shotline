package ingest

import (
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/http"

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

// Register mounts the device-facing routes on mux behind authentication.
func (h *Handler) Register(mux *http.ServeMux) {
	authed := auth.Middleware(h.svc)
	mux.Handle("POST /v1/sessions", authed(http.HandlerFunc(h.startSession)))
	mux.Handle("POST /v1/sessions/{id}/shots", authed(http.HandlerFunc(h.recordShot)))
	mux.Handle("POST /v1/sessions/{id}/close", authed(http.HandlerFunc(h.closeSession)))
}

func (h *Handler) startSession(w http.ResponseWriter, r *http.Request) {
	dev, body, idem, ok := h.prepare(w, r, false)
	if !ok {
		return
	}
	if len(body) > 0 {
		httpx.Error(w, r, http.StatusBadRequest, "request body must be empty")
		return
	}
	resp, err := h.svc.StartSession(r.Context(), dev, idem)
	h.respond(w, r, resp, err)
}

func (h *Handler) recordShot(w http.ResponseWriter, r *http.Request) {
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, "session not found")
		return
	}
	// Devices retry on flaky gym Wi-Fi, so shots must carry a key.
	dev, body, idem, ok := h.prepare(w, r, true)
	if !ok {
		return
	}
	var req ShotRequest
	if err := httpx.DecodeStrict(body, &req); err != nil {
		httpx.Error(w, r, http.StatusBadRequest, err.Error())
		return
	}
	if errs := req.Validate(h.svc.now()); errs != nil {
		httpx.WriteProblem(w, r, httpx.Problem{
			Status: http.StatusUnprocessableEntity,
			Title:  "Invalid shot",
			Errors: errs,
		})
		return
	}
	resp, err := h.svc.RecordShot(r.Context(), dev, sessionID, req, idem)
	h.respond(w, r, resp, err)
}

func (h *Handler) closeSession(w http.ResponseWriter, r *http.Request) {
	sessionID, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		httpx.Error(w, r, http.StatusNotFound, "session not found")
		return
	}
	dev, _, idem, ok := h.prepare(w, r, false)
	if !ok {
		return
	}
	resp, err := h.svc.CloseSession(r.Context(), dev, sessionID, idem)
	h.respond(w, r, resp, err)
}

// prepare reads what every write endpoint needs: the device, the raw body
// and the idempotency key with a hash of the request it guards.
func (h *Handler) prepare(w http.ResponseWriter, r *http.Request, keyRequired bool) (auth.Device, []byte, Idem, bool) {
	dev, ok := auth.FromContext(r.Context())
	if !ok {
		httpx.Error(w, r, http.StatusUnauthorized, "not authenticated")
		return auth.Device{}, nil, Idem{}, false
	}
	key := r.Header.Get("Idempotency-Key")
	switch {
	case key == "" && keyRequired:
		httpx.Error(w, r, http.StatusBadRequest, "Idempotency-Key header is required")
		return auth.Device{}, nil, Idem{}, false
	case len(key) > 255:
		httpx.Error(w, r, http.StatusBadRequest, "Idempotency-Key must be at most 255 characters")
		return auth.Device{}, nil, Idem{}, false
	}
	body, err := httpx.ReadBody(w, r)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, httpx.ErrBodyTooLarge) {
			status = http.StatusRequestEntityTooLarge
		}
		httpx.Error(w, r, status, err.Error())
		return auth.Device{}, nil, Idem{}, false
	}
	// The hash binds the key to this exact request: same key with a
	// different path or body is a client bug, not a retry.
	sum := sha256.New()
	sum.Write([]byte(r.Method + " " + r.URL.Path + "\n"))
	sum.Write(body)
	return dev, body, Idem{Key: key, RequestHash: sum.Sum(nil)}, true
}

func (h *Handler) respond(w http.ResponseWriter, r *http.Request, resp Response, err error) {
	switch {
	case errors.Is(err, ErrSessionNotFound):
		httpx.Error(w, r, http.StatusNotFound, err.Error())
	case errors.Is(err, ErrSessionClosed), errors.Is(err, ErrDuplicateSeq):
		httpx.Error(w, r, http.StatusConflict, err.Error())
	case errors.Is(err, ErrKeyReused):
		httpx.Error(w, r, http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		h.log.ErrorContext(r.Context(), "ingest request failed", "err", err,
			"request_id", httpx.RequestID(r.Context()))
		httpx.Error(w, r, http.StatusInternalServerError, "internal error")
	default:
		if resp.Replayed {
			w.Header().Set("Idempotent-Replayed", "true")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.Status)
		_, _ = w.Write(resp.Body)
	}
}
