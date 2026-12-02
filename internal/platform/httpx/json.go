package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
)

const maxBodyBytes = 1 << 20 // 1 MiB is far more than any shot payload needs.

// ErrBodyTooLarge is returned by ReadBody for bodies over the limit.
var ErrBodyTooLarge = fmt.Errorf("body exceeds %d bytes", maxBodyBytes)

// WriteJSON writes v as JSON with the given status code.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("write json response", "err", err)
	}
}

// ReadBody reads the whole request body, refusing anything over 1 MiB.
// Handlers that need the raw bytes (e.g. to hash them) use this directly.
func ReadBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return nil, ErrBodyTooLarge
		}
		return nil, fmt.Errorf("read body: %w", err)
	}
	return b, nil
}

// DecodeStrict decodes b into dst: unknown fields and trailing data are
// rejected so client bugs surface early instead of being silently ignored.
func DecodeStrict(b []byte, dst any) error {
	if len(bytes.TrimSpace(b)) == 0 {
		return errors.New("body must not be empty")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid json: %w", err)
	}
	if dec.More() {
		return errors.New("body must contain a single json object")
	}
	return nil
}

// DecodeJSON reads and strictly decodes the request body into dst.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	b, err := ReadBody(w, r)
	if err != nil {
		return err
	}
	return DecodeStrict(b, dst)
}

// NotFound is the catch-all handler so unknown routes also get a
// problem+json body instead of net/http's plain-text default.
func NotFound(w http.ResponseWriter, r *http.Request) {
	Error(w, r, http.StatusNotFound, "no route for "+r.Method+" "+r.URL.Path)
}
