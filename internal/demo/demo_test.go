package demo_test

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/demo"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// fakeChecker answers CheckSession with err.
type fakeChecker struct{ err error }

func (f fakeChecker) CheckSession(context.Context, uuid.UUID, uuid.UUID) error { return f.err }

var (
	secret = []byte("test-secret")
	watch  = auth.NewTokens(auth.PurposeWatch, secret, time.Hour)
	chat   = auth.NewTokens(auth.PurposeChat, secret, time.Hour)
)

func serve(t *testing.T, checker demo.SessionChecker, s *demo.Session, path string) *httptest.ResponseRecorder {
	t.Helper()
	mux := http.NewServeMux()
	demo.NewHandler(checker, watch, chat, s, slog.New(slog.DiscardHandler)).Register(mux)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

func TestIndex(t *testing.T) {
	rec := serve(t, fakeChecker{}, nil, "/")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `href="/demo"`) {
		t.Fatalf("GET / = %d, body without the demo link", rec.Code)
	}
	// "/{$}" matches only the root, so unknown paths stay 404.
	if rec := serve(t, fakeChecker{}, nil, "/nope"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /nope = %d, want 404", rec.Code)
	}
}

func TestOpenRedirectsWithFreshTokens(t *testing.T) {
	s := &demo.Session{AthleteID: uuid.New(), SessionID: uuid.New()}
	rec := serve(t, fakeChecker{}, s, "/demo")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("GET /demo = %d, want 303", rec.Code)
	}

	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if loc.Path != "/watch/"+s.SessionID.String() {
		t.Fatalf("redirect path = %s", loc.Path)
	}
	// The watch token opens this session, the chat token this athlete.
	if got, err := watch.Verify(loc.Query().Get("token")); err != nil || got != s.SessionID {
		t.Fatalf("watch token: %v, %v", got, err)
	}
	frag, _ := url.ParseQuery(loc.Fragment)
	if got, err := chat.Verify(frag.Get("chat")); err != nil || got != s.AthleteID {
		t.Fatalf("chat token: %v, %v", got, err)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", cc)
	}
}

func TestOpenWithoutDemo(t *testing.T) {
	if rec := serve(t, fakeChecker{}, nil, "/demo"); rec.Code != http.StatusNotFound {
		t.Fatalf("GET /demo without a demo = %d, want 404", rec.Code)
	}
}

func TestOpenWhenSessionIsGone(t *testing.T) {
	s := &demo.Session{AthleteID: uuid.New(), SessionID: uuid.New()}
	rec := serve(t, fakeChecker{err: stats.ErrSessionNotFound}, s, "/demo")
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /demo = %d, want 503", rec.Code)
	}
	if rec.Header().Get("Location") != "" {
		t.Fatal("redirected to a session that does not exist")
	}
}

func TestSessionFromEnv(t *testing.T) {
	a, s := uuid.NewString(), uuid.NewString()
	tests := []struct {
		name         string
		athlete, ses string
		wantOK       bool
		wantErr      bool
	}{
		{name: "not configured", wantOK: false},
		{name: "both set", athlete: a, ses: s, wantOK: true},
		{name: "only one set", athlete: a, wantErr: true},
		{name: "not a uuid", athlete: "x", ses: s, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DEMO_ATHLETE_ID", tt.athlete)
			t.Setenv("DEMO_SESSION_ID", tt.ses)
			got, ok, err := demo.SessionFromEnv()
			if (err != nil) != tt.wantErr || ok != tt.wantOK {
				t.Fatalf("ok=%v err=%v, want ok=%v err=%v", ok, err, tt.wantOK, tt.wantErr)
			}
			if ok && (got.AthleteID.String() != a || got.SessionID.String() != s) {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
