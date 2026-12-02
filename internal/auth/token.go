package auth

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

// ErrBadToken is returned for any token that is malformed, forged, expired
// or issued for another purpose. Callers get one error on purpose: telling
// an attacker which check failed only helps them.
var ErrBadToken = errors.New("invalid or expired token")

// Purposes a token can be issued for. Each purpose is mixed into the
// signature, so a token is only valid for the one it was issued for.
const (
	// PurposeWatch grants read access to one session's live view; the
	// subject is a session id.
	PurposeWatch = "watch"
	// PurposeChat lets a browser talk to the coach about one athlete's
	// data; the subject is an athlete id.
	PurposeChat = "chat"
)

// Tokens issues and verifies short-lived credentials for browsers. A
// device's API key can write shots, so it must not end up in a browser or
// on a screen in the gym; a token grants one narrow thing, and only for a
// while.
//
// Tokens are signed with HMAC-SHA256 instead of stored: any instance can
// verify one without a database round trip, as long as all instances
// share the secret.
type Tokens struct {
	purpose string
	secret  []byte
	ttl     time.Duration
	now     func() time.Time
}

// NewTokens returns Tokens for purpose, signing with secret; tokens live
// for ttl. Different purposes may share a secret: a token issued for one is
// rejected by the others, because the purpose is part of what is signed.
func NewTokens(purpose string, secret []byte, ttl time.Duration) *Tokens {
	return &Tokens{purpose: purpose, secret: secret, ttl: ttl, now: time.Now}
}

// claims are packed as 16-byte subject id + 8-byte unix expiry.
const claimsLen = 16 + 8

// Issue returns a token for subject and when it expires.
func (t *Tokens) Issue(subject uuid.UUID) (string, time.Time) {
	exp := t.now().Add(t.ttl).Truncate(time.Second)
	claims := make([]byte, claimsLen)
	copy(claims, subject[:])
	binary.BigEndian.PutUint64(claims[16:], uint64(exp.Unix())) //nolint:gosec // post-1970 time
	enc := base64.RawURLEncoding
	return enc.EncodeToString(claims) + "." + enc.EncodeToString(t.sign(claims)), exp
}

// Verify checks token and returns the subject it grants access to.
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
	// The purpose comes first and ends in a zero byte, which no purpose
	// contains, so purpose+claims can only be read one way.
	mac.Write([]byte(t.purpose))
	mac.Write([]byte{0})
	mac.Write(claims)
	return mac.Sum(nil)
}
