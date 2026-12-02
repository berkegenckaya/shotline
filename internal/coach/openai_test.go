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
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/berkegenckaya/shotline/internal/coach"
)

// fakeAPI stands in for the OpenAI API: it records the last request and
// answers with whatever reply writes. No network, no cost.
type fakeAPI struct {
	path  string
	body  map[string]any
	reply func(w http.ResponseWriter)
}

func (f *fakeAPI) client(t *testing.T) openai.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		f.path, f.body = r.URL.Path, nil
		_ = json.Unmarshal(data, &f.body)
		f.reply(w)
	}))
	t.Cleanup(srv.Close)
	return openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0))
}

// completion builds a chat completion response.
func completion(model, finish, content, refusal string) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-test", "object": "chat.completion", "created": 1, "model": model,
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": finish,
				"message": map[string]any{"role": "assistant", "content": content, "refusal": refusal},
			}},
			"usage": map[string]any{"prompt_tokens": 1000, "completion_tokens": 500, "total_tokens": 1500},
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

func TestOpenAI(t *testing.T) {
	ctx := context.Background()
	in := input()
	price := coach.Price{InputPerM: 2, OutputPerM: 8} // made-up test prices

	t.Run("an empty model means the default", func(t *testing.T) {
		api := &fakeAPI{reply: completion("m", "stop", validJSON(t), "")}
		if _, err := coach.NewOpenAI(api.client(t), "", price).Summarize(ctx, in); err != nil {
			t.Fatal(err)
		}
		if api.body["model"] != coach.DefaultModel {
			t.Errorf("model = %v, want %s", api.body["model"], coach.DefaultModel)
		}
	})

	t.Run("sends the prompt and the session's schema, strictly", func(t *testing.T) {
		api := &fakeAPI{reply: completion("test-model-2026-01-01", "stop", validJSON(t), "")}
		c := coach.NewOpenAI(api.client(t), "test-model", price)
		res, err := c.Summarize(ctx, in)
		if err != nil {
			t.Fatal(err)
		}

		b := api.body
		if api.path != "/chat/completions" || b["model"] != "test-model" {
			t.Errorf("request to %s for model %v", api.path, b["model"])
		}
		msgs := b["messages"].([]any)
		if m := msgs[0].(map[string]any); m["role"] != "system" || m["content"] != coach.SystemPrompt() {
			t.Error("first message is not the v1 system prompt")
		}
		if m := msgs[1].(map[string]any); m["role"] != "user" || m["content"] != coach.UserPrompt(in) {
			t.Errorf("user message = %v", m)
		}
		js := b["response_format"].(map[string]any)["json_schema"].(map[string]any)
		if js["strict"] != true {
			t.Error("structured output must be strict")
		}
		// Round-trip the schema we built through JSON to compare like with like.
		var want any
		data, _ := json.Marshal(coach.Schema(in))
		_ = json.Unmarshal(data, &want)
		if !reflect.DeepEqual(js["schema"], want) {
			t.Errorf("schema sent = %v", js["schema"])
		}

		if !reflect.DeepEqual(res.Summary, valid()) {
			t.Errorf("summary = %+v", res.Summary)
		}
		// The response's model is recorded: it names the exact snapshot.
		if res.Model != "test-model-2026-01-01" || res.PromptVersion != coach.PromptVersion {
			t.Errorf("metadata = %q %q", res.Model, res.PromptVersion)
		}
		// 1000 input tokens at $2/M plus 500 output tokens at $8/M.
		if !res.Usage.PriceKnown || math.Abs(res.Usage.CostUSD-0.006) > 1e-12 {
			t.Errorf("usage = %+v, want cost 0.006", res.Usage)
		}
	})

	t.Run("without a price the cost is unknown, not zero", func(t *testing.T) {
		api := &fakeAPI{reply: completion("m", "stop", validJSON(t), "")}
		c := coach.NewOpenAI(api.client(t), "m", coach.Price{})
		res, err := c.Summarize(ctx, in)
		if err != nil || res.Usage.PriceKnown || res.Usage.InputTokens != 1000 {
			t.Fatalf("got %+v, %v", res.Usage, err)
		}
	})

	failures := []struct {
		name  string
		reply func(http.ResponseWriter)
		want  error // nil: any error that is neither of the two below
	}{
		{"a refusal is final", completion("m", "stop", "", "I can't help with that."), coach.ErrRefused},
		{"a content filter stop is final", completion("m", "content_filter", "", ""), coach.ErrRefused},
		{"cut-off output is invalid", completion("m", "length", `{"headline":"So`, ""), coach.ErrInvalid},
		{"unknown fields are invalid", completion("m", "stop",
			`{"headline":"h","strengths":[],"focus":[],"mood":"great"}`, ""), coach.ErrInvalid},
		{"a server error stays retryable", func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"message":"boom","type":"server_error"}}`))
		}, nil},
	}
	for _, tt := range failures {
		t.Run(tt.name, func(t *testing.T) {
			api := &fakeAPI{reply: tt.reply}
			c := coach.NewOpenAI(api.client(t), "m", price)
			_, err := c.Summarize(ctx, in)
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

func TestPriceFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	got, err := coach.PriceFromEnv(env(map[string]string{"COACH_PRICE_IN": "0.10", "COACH_PRICE_OUT": "0.5"}))
	if err != nil || got != (coach.Price{InputPerM: 0.10, OutputPerM: 0.5}) {
		t.Errorf("PriceFromEnv = %+v, %v", got, err)
	}
	if got, err := coach.PriceFromEnv(env(nil)); err != nil || got != (coach.Price{}) {
		t.Errorf("unset: %+v, %v; want zero price", got, err)
	}
	for _, bad := range []string{"-1", "abc", "NaN", "Inf"} {
		if _, err := coach.PriceFromEnv(env(map[string]string{"COACH_PRICE_OUT": bad})); err == nil {
			t.Errorf("COACH_PRICE_OUT=%q accepted", bad)
		}
	}
}
