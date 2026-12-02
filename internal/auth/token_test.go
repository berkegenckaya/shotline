package auth

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTokens(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	tokens := NewTokens(PurposeWatch, []byte("test-secret"), time.Hour)
	tokens.now = func() time.Time { return now }
	session := uuid.New()

	token, exp := tokens.Issue(session)
	if want := now.Add(time.Hour); !exp.Equal(want) {
		t.Errorf("expires %v, want %v", exp, want)
	}

	t.Run("valid token yields its session", func(t *testing.T) {
		got, err := tokens.Verify(token)
		if err != nil || got != session {
			t.Fatalf("Verify = %v, %v; want %v", got, err, session)
		}
	})

	t.Run("expired token is rejected", func(t *testing.T) {
		later := *tokens
		later.now = func() time.Time { return now.Add(time.Hour) }
		if _, err := later.Verify(token); !errors.Is(err, ErrBadToken) {
			t.Fatalf("err = %v, want ErrBadToken", err)
		}
	})

	t.Run("token signed with another secret is rejected", func(t *testing.T) {
		other := NewTokens(PurposeWatch, []byte("other-secret"), time.Hour)
		other.now = tokens.now
		forged, _ := other.Issue(session)
		if _, err := tokens.Verify(forged); !errors.Is(err, ErrBadToken) {
			t.Fatalf("err = %v, want ErrBadToken", err)
		}
	})

	t.Run("token issued for another purpose is rejected", func(t *testing.T) {
		// Same secret, same subject: only the purpose differs. A watch
		// token for a session must not open the chat of an athlete whose
		// id happens to be the same bytes.
		chat := NewTokens(PurposeChat, []byte("test-secret"), time.Hour)
		chat.now = tokens.now
		if _, err := chat.Verify(token); !errors.Is(err, ErrBadToken) {
			t.Fatalf("err = %v, want ErrBadToken", err)
		}
	})

	t.Run("tampered claims are rejected", func(t *testing.T) {
		// Swap in the claims of a token for another session, keeping the
		// original signature: the kind of edit an attacker would try.
		otherToken, _ := tokens.Issue(uuid.New())
		tampered := otherToken[:len(token)-44] + token[len(token)-44:]
		if _, err := tokens.Verify(tampered); !errors.Is(err, ErrBadToken) {
			t.Fatalf("err = %v, want ErrBadToken", err)
		}
	})

	t.Run("garbage is rejected", func(t *testing.T) {
		for _, tok := range []string{"", "abc", "abc.def", "!!.!!", token + "x"} {
			if _, err := tokens.Verify(tok); !errors.Is(err, ErrBadToken) {
				t.Errorf("Verify(%q) err = %v, want ErrBadToken", tok, err)
			}
		}
	})
}
