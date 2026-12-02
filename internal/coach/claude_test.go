package coach_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/berkegenckaya/shotline/internal/coach"
)

// fakeAPI stands in for the Claude API: it records the last request and
// answers with whatever reply returns. No network, no cost.
type fakeAPI struct {
	body   map[string]any
	header http.Header
	reply  func(w http.ResponseWriter)
}

func (f *fakeAPI) client(t *testing.T) anthropic.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		f.body = nil
		_ = json.Unmarshal(data, &f.body)
		f.header = r.Header.Clone()
		f.reply(w)
	}))
	t.Cleanup(srv.Close)
	return anthropic.NewClient(
		option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0))
}

// message builds an API response whose text block is text.
func message(model, stop, text string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": model,
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": stop,
			"usage":       map[string]any{"input_tokens": 1000, "output_tokens": 500},
		})
	}
}

func validJSON(t *testing.T) string {
	t.Helper()
	data, err := json.Marshal(valid())
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestClaude(t *testing.T) {
	ctx := context.Background()
	in := input()

	t.Run("sends the prompt, the session's schema and the fallback", func(t *testing.T) {
		api := &fakeAPI{reply: message("claude-opus-5-5", "end_turn", validJSON(t))}
		res, err := coach.NewClaude(api.client(t), "").Summarize(ctx, in)
		if err != nil {
			t.Fatal(err)
		}

		b := api.body
		if b["model"] != "claude-opus-5-5" {
			t.Errorf("model = %v", b["model"])
		}
		if got := b["system"].([]any)[0].(map[string]any)["text"]; got != coach.SystemPrompt() {
			t.Error("system prompt is not prompt v1")
		}
		user := b["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"]
		if user != coach.UserPrompt(in) {
			t.Errorf("user message = %v", user)
		}
		out := b["output_config"].(map[string]any)
		if out["effort"] != "medium" {
			t.Errorf("effort = %v", out["effort"])
		}
		// Round-trip the schema we built through JSON to compare like with like.
		var want any
		data, _ := json.Marshal(coach.Schema(in))
		_ = json.Unmarshal(data, &want)
		if got := out["format"].(map[string]any)["schema"]; !reflect.DeepEqual(got, want) {
			t.Errorf("schema sent = %v", got)
		}
		if b["fallbacks"] != "default" {
			t.Errorf("fallbacks = %v", b["fallbacks"])
		}
		if !strings.Contains(api.header.Get("Anthropic-Beta"), "server-side-fallback-2026-07-01") {
			t.Errorf("beta header = %q", api.header.Get("Anthropic-Beta"))
		}

		if !reflect.DeepEqual(res.Summary, valid()) {
			t.Errorf("summary = %+v", res.Summary)
		}
		if res.Model != "claude-opus-5-5" || res.PromptVersion != coach.PromptVersion {
			t.Errorf("metadata = %q %q", res.Model, res.PromptVersion)
		}
		// 1000 input tokens at $4/M plus 500 output tokens at $20/M.
		if math.Abs(res.Usage.CostUSD-0.014) > 1e-12 {
			t.Errorf("cost = %v, want 0.014", res.Usage.CostUSD)
		}
	})

	t.Run("records the model that actually answered", func(t *testing.T) {
		api := &fakeAPI{reply: message("claude-opus-5", "end_turn", validJSON(t))}
		res, err := coach.NewClaude(api.client(t), "").Summarize(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		if res.Model != "claude-opus-5" || math.Abs(res.Usage.CostUSD-0.0175) > 1e-12 {
			t.Errorf("model %q cost %v, want the fallback's model and price", res.Model, res.Usage.CostUSD)
		}
	})

	failures := []struct {
		name  string
		reply func(http.ResponseWriter)
		want  error // nil: any error that is neither of the two below
	}{
		{"a refusal is final", message("claude-opus-5-5", "refusal", ""), coach.ErrRefused},
		{"cut-off output is invalid", message("claude-opus-5-5", "max_tokens", `{"headline":"So`), coach.ErrInvalid},
		{"unknown fields are invalid", message("claude-opus-5-5", "end_turn",
			`{"headline":"h","strengths":[],"focus":[],"mood":"great"}`), coach.ErrInvalid},
		{"a server error stays retryable", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"api_error","message":"boom"}}`))
		}, nil},
	}
	for _, tt := range failures {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{reply: tt.reply}
			_, err := coach.NewClaude(api.client(t), "").Summarize(ctx, in)
			if err == nil {
				t.Fatal("want an error")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
			if tt.want == nil && (errors.Is(err, coach.ErrInvalid) || errors.Is(err, coach.ErrRefused)) {
				t.Fatalf("got %v, want a plain, retryable error", err)
			}
		})
	}
}
