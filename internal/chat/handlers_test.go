package chat_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/auth"
	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

type sse struct {
	event string
	data  map[string]any
}

// readSSE parses a whole event stream.
func readSSE(t *testing.T, body io.Reader) []sse {
	t.Helper()
	var out []sse
	var cur sse
	sc := bufio.NewScanner(body)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &cur.data); err != nil {
				t.Fatalf("bad data line %q: %v", line, err)
			}
		case line == "":
			if cur.event != "" {
				out = append(out, cur)
			}
			cur = sse{}
		}
	}
	return out
}

type chatServer struct {
	t      *testing.T
	url    string
	model  *chat.Scripted
	tokens *auth.Tokens
}

// newChatServer serves the chat routes over a real database. Device key
// "slk_<athlete id>" authenticates as that athlete.
func newChatServer(t *testing.T, daily chat.DailyLimits, replies ...chat.Reply) (*chatServer, *golfer, *golfer) {
	t.Helper()
	pool, _ := pgtest.New(t)
	me, stranger := newGolfer(t, pool), newGolfer(t, pool)

	model := chat.NewScripted(replies...)
	limits := chat.DefaultLimits()
	agent := chat.NewAgent(model, chat.NewTools(stats.NewService(pool)), limits, quiet)
	tokens := auth.NewTokens(auth.PurposeChat, []byte("secret"), time.Hour)
	h := chat.NewHandler(agent, chat.NewStore(pool), tokens, daily, quiet)

	finder := auth.FinderFunc(func(_ context.Context, hash []byte) (auth.Device, error) {
		for _, g := range []*golfer{me, stranger} {
			if string(hash) == string(auth.HashKey("slk_"+g.athlete.String())) {
				return auth.Device{ID: g.device, AthleteID: g.athlete}, nil
			}
		}
		return auth.Device{}, auth.ErrUnknownKey
	})
	mux := http.NewServeMux()
	h.Register(mux, finder)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return &chatServer{t: t, url: srv.URL, model: model, tokens: tokens}, me, stranger
}

// reply is a finished response. do reads and closes the body itself, so
// no test can leak one; answers stream, but the server ends each stream.
type reply struct {
	StatusCode int
	Header     http.Header
	Body       []byte
}

func (s *chatServer) do(method, path, bearer, body string) reply {
	s.t.Helper()
	req, err := http.NewRequest(method, s.url+path, strings.NewReader(body))
	if err != nil {
		s.t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		s.t.Fatal(err)
	}
	return reply{StatusCode: resp.StatusCode, Header: resp.Header, Body: b}
}

func (s *chatServer) json(resp reply, want int) map[string]any {
	s.t.Helper()
	if resp.StatusCode != want {
		s.t.Fatalf("status %d, want %d: %s", resp.StatusCode, want, resp.Body)
	}
	var v map[string]any
	if err := json.Unmarshal(resp.Body, &v); err != nil {
		s.t.Fatal(err)
	}
	return v
}

// start gets a chat token with g's device key and opens a conversation.
func (s *chatServer) start(g *golfer) (token, conv string) {
	s.t.Helper()
	tok := s.json(s.do("POST", "/v1/chat/token", "slk_"+g.athlete.String(), ""), http.StatusCreated)
	token = tok["token"].(string)
	c := s.json(s.do("POST", "/v1/chat/conversations", token, ""), http.StatusCreated)
	return token, c["id"].(string)
}

func (s *chatServer) ask(token, conv, text string) []sse {
	s.t.Helper()
	b, _ := json.Marshal(map[string]string{"text": text})
	resp := s.do("POST", "/v1/chat/conversations/"+conv+"/messages", token, string(b))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		s.t.Fatalf("ask: status %d %q: %s", resp.StatusCode, resp.Header.Get("Content-Type"), resp.Body)
	}
	return readSSE(s.t, bytes.NewReader(resp.Body))
}

func names(events []sse) string {
	n := make([]string, len(events))
	for i, e := range events {
		n[i] = e.event
	}
	return strings.Join(n, ",")
}

func TestHandlerAnswersAndKeepsHistory(t *testing.T) {
	srv, me, _ := newChatServer(t, chat.DailyLimits{},
		chat.CallTools(0.001, call("a", "list_sessions", `{"since":null,"until":null,"limit":null}`)),
		chat.Say("You have no sessions yet.", 0.001),
	)
	token, conv := srv.start(me)

	events := srv.ask(token, conv, "  How many sessions do I have?  ")
	if got := names(events); got != "tool_start,tool_end,text,text,done" {
		t.Fatalf("events = %s", got)
	}
	if done := events[len(events)-1].data; done["text"] != "You have no sessions yet." {
		t.Errorf("done = %v", done)
	}
	if req := srv.model.Requests()[0]; req.Messages[0].Text != "How many sessions do I have?" {
		t.Errorf("question sent as %q, want it trimmed", req.Messages[0].Text)
	}

	history := srv.json(srv.do("GET", "/v1/chat/conversations/"+conv, token, ""), http.StatusOK)
	msgs := history["messages"].([]any)
	// Tool results stay on the server; the page sees what was said and
	// which tools a reply used.
	if len(msgs) != 3 {
		t.Fatalf("history = %v, want question, tool-using reply, answer", msgs)
	}
	tool := msgs[1].(map[string]any)["tools"].([]any)[0].(map[string]any)
	if tool["name"] != "list_sessions" || tool["summary"] != "no sessions" {
		t.Errorf("reply tool = %v, want list_sessions finding no sessions", tool)
	}
}

func TestHandlerAuthorization(t *testing.T) {
	srv, me, stranger := newChatServer(t, chat.DailyLimits{})
	_, conv := srv.start(me)
	strangerToken, _ := srv.start(stranger)

	t.Run("no token", func(t *testing.T) {
		if resp := srv.do("POST", "/v1/chat/conversations", "", ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", resp.StatusCode)
		}
	})
	t.Run("a watch token is not a chat token", func(t *testing.T) {
		watch := auth.NewTokens(auth.PurposeWatch, []byte("secret"), time.Hour)
		tok, _ := watch.Issue(me.athlete)
		if resp := srv.do("GET", "/v1/chat/conversations/"+conv, tok, ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", resp.StatusCode)
		}
	})
	t.Run("a device key is not a chat token", func(t *testing.T) {
		if resp := srv.do("GET", "/v1/chat/conversations/"+conv, "slk_"+me.athlete.String(), ""); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", resp.StatusCode)
		}
	})
	t.Run("another athlete's conversation is not found", func(t *testing.T) {
		if resp := srv.do("GET", "/v1/chat/conversations/"+conv, strangerToken, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("read: status %d, want 404", resp.StatusCode)
		}
		resp := srv.do("POST", "/v1/chat/conversations/"+conv+"/messages", strangerToken, `{"text":"hi"}`)
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("ask: status %d, want 404", resp.StatusCode)
		}
		if n := len(srv.model.Requests()); n != 0 {
			t.Errorf("the model was called %d times", n)
		}
	})
}

func TestHandlerRejectsBadQuestions(t *testing.T) {
	srv, me, _ := newChatServer(t, chat.DailyLimits{})
	token, conv := srv.start(me)
	for _, body := range []string{``, `{"text":"   "}`, `{"text":"` + strings.Repeat("a", chat.MaxQuestionChars+1) + `"}`, `{"text":"hi","athlete_id":"x"}`} {
		resp := srv.do("POST", "/v1/chat/conversations/"+conv+"/messages", token, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("body %.40q: status %d, want 400", body, resp.StatusCode)
		}
	}
}

func TestHandlerDailyLimit(t *testing.T) {
	srv, me, _ := newChatServer(t, chat.DailyLimits{Questions: 2},
		chat.Say("one", 0), chat.Say("two", 0), chat.Say("three", 0))
	token, conv := srv.start(me)
	srv.ask(token, conv, "q1")
	srv.ask(token, conv, "q2")

	resp := srv.do("POST", "/v1/chat/conversations/"+conv+"/messages", token, `{"text":"q3"}`)
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("third question: status %d, want 429", resp.StatusCode)
	}
	if n := len(srv.model.Requests()); n != 2 {
		t.Errorf("model called %d times, want 2", n)
	}
}

func TestHandlerFailedAnswerIsStillStored(t *testing.T) {
	srv, me, _ := newChatServer(t, chat.DailyLimits{},
		chat.Reply{Err: errors.New("provider down: key sk-secret rejected")},
		chat.Say("Here you go.", 0),
	)
	token, conv := srv.start(me)

	events := srv.ask(token, conv, "first try")
	last := events[len(events)-1]
	if last.event != "error" || strings.Contains(last.data["error"].(string), "sk-secret") {
		t.Fatalf("last event = %+v, want a generic error", last)
	}

	// The question was kept, so the conversation continues from it.
	srv.ask(token, conv, "second try")
	msgs := srv.json(srv.do("GET", "/v1/chat/conversations/"+conv, token, ""), http.StatusOK)["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("history = %v, want both questions and the answer", msgs)
	}
	if req := srv.model.Requests()[1]; len(req.Messages) != 2 || req.Messages[0].Text != "first try" {
		t.Errorf("second call saw %+v", req.Messages)
	}
}

func TestHandlerUnknownConversation(t *testing.T) {
	srv, me, _ := newChatServer(t, chat.DailyLimits{})
	token, _ := srv.start(me)
	for _, id := range []string{uuid.NewString(), "not-a-uuid"} {
		if resp := srv.do("GET", "/v1/chat/conversations/"+id, token, ""); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s: status %d, want 404", id, resp.StatusCode)
		}
	}
}
