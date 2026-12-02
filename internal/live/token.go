package live

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ErrBadToken is returned for any token that is malformed, forged or expired.
// Callers get one error on purpose: telling an attacker which check failed
// only helps them.
var ErrBadToken = errors.New("invalid or expired watch token")

// Tokens issues and verifies watch tokens: read-only, single-session,
// short-lived credentials for live views. A device's API key can write
// shots, so it must not end up in a browser or on a screen in the gym;
// a watch token can only watch one session, and only for a while.
//
// Tokens are signed with HMAC-SHA256 instead of stored: any instance can
// verify one without a database round trip, as long as all instances
// share the secret.
type Tokens struct {
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

// NewTokens returns Tokens signing with secret; tokens live for ttl.
func NewTokens(secret []byte, ttl time.Duration) *Tokens {
	return &Tokens{secret: secret, ttl: ttl, now: time.Now}
}

// claims are packed as 16-byte session id + 8-byte unix expiry.
const claimsLen = 16 + 8

// Issue returns a token for session and when it expires.
func (t *Tokens) Issue(session uuid.UUID) (string, time.Time) {
	exp := t.now().Add(t.ttl).Truncate(time.Second)
	claims := make([]byte, claimsLen)
	copy(claims, session[:])
	binary.BigEndian.PutUint64(claims[16:], uint64(exp.Unix())) //nolint:gosec // post-1970 time
	enc := base64.RawURLEncoding
	return enc.EncodeToString(claims) + "." + enc.EncodeToString(t.sign(claims)), exp
}

// Verify checks token and returns the session it grants access to.
func (t *Tokens) Verify(token string) (uuid.UUID, error) {
	claimsPart, sigPart, ok := strings.Cut(token, ".")
	if !ok {
		return uuid.Nil, ErrBadToken
	}
	enc := base64.RawURLEncoding
	claims, err1 := enc.DecodeString(claimsPart)
	sig, err2 := enc.DecodeString(sigPart)
	if err1 != nil || err2 != nil || len(claims) != claimsLen {
		return uuid.Nil, ErrBadToken
	}
	// hmac.Equal takes the same time whether the first or the last byte
	// differs, so response timing cannot be used to guess a signature.
	if !hmac.Equal(sig, t.sign(claims)) {
		return uuid.Nil, ErrBadToken
	}
	exp := time.Unix(int64(binary.BigEndian.Uint64(claims[16:])), 0) //nolint:gosec // we signed it
	if !t.now().Before(exp) {
		return uuid.Nil, ErrBadToken
	}
	return uuid.UUID(claims[:16]), nil
}

func (t *Tokens) sign(claims []byte) []byte {
	mac := hmac.New(sha256.New, t.secret)
	mac.Write(claims)
	return mac.Sum(nil)
}
