// Package auth authenticates launch monitors with per-device API keys.
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/platform/httpx"
)

const keyPrefix = "slk_"

// Device is the authenticated caller of a request.
type Device struct {
	ID        uuid.UUID
	AthleteID uuid.UUID
}

// NewAPIKey returns a fresh random key (shown to the user once) and the hash
// to store. 32 random bytes cannot be guessed, so a fast hash is enough here;
// slow hashes like bcrypt exist for low-entropy human passwords.
func NewAPIKey() (key string, hash []byte, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", nil, err
	}
	key = keyPrefix + base64.RawURLEncoding.EncodeToString(b[:])
	return key, HashKey(key), nil
}

// HashKey returns the SHA-256 of key.
func HashKey(key string) []byte {
	sum := sha256.Sum256([]byte(key))
	return sum[:]
}

// DeviceFinder looks up an active device by key hash. The database
// implements it; tests can pass a map-backed fake.
type DeviceFinder interface {
	FindDevice(ctx context.Context, keyHash []byte) (Device, error)
}

// ErrUnknownKey is returned by a DeviceFinder when no active device matches.
var ErrUnknownKey = errors.New("unknown or revoked api key")

type ctxKey struct{}

// FromContext returns the device stored by Middleware.
func FromContext(ctx context.Context) (Device, bool) {
	d, ok := ctx.Value(ctxKey{}).(Device)
	return d, ok
}

// Middleware requires "Authorization: Bearer <key>" and stores the device
// in the request context.
func Middleware(finder DeviceFinder) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !ok || !strings.HasPrefix(key, keyPrefix) {
				w.Header().Set("WWW-Authenticate", `Bearer realm="shotline"`)
				httpx.Error(w, r, http.StatusUnauthorized, "missing or malformed api key")
				return
			}
			device, err := finder.FindDevice(r.Context(), HashKey(key))
			switch {
			case errors.Is(err, ErrUnknownKey):
				httpx.Error(w, r, http.StatusUnauthorized, "invalid api key")
				return
			case err != nil:
				httpx.Error(w, r, http.StatusServiceUnavailable, "could not verify api key")
				return
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, device)))
		})
	}
}

// FinderFunc adapts a plain function to DeviceFinder.
type FinderFunc func(ctx context.Context, keyHash []byte) (Device, error)

// FindDevice implements DeviceFinder.
func (f FinderFunc) FindDevice(ctx context.Context, keyHash []byte) (Device, error) {
	return f(ctx, keyHash)
}
