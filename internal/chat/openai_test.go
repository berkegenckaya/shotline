package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/option"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/coach"
)

// streamAPI stands in for the streaming endpoint: it records the request
// body and answers with the given chunks as Server-Sent Events.
func streamAPI(t *testing.T, body *map[string]any, chunks ...map[string]any) openai.Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(data, body)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			c["id"], c["object"], c["created"] = "chatcmpl-test", "chat.completion.chunk", 1
			if _, ok := c["model"]; !ok {
				c["model"] = "test-model-2026"
			}
			if _, ok := c["choices"]; !ok {
				c["choices"] = []any{}
			}
			b, _ := json.Marshal(c)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(srv.Close)
	return openai.NewClient(option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0))
}

func delta(d map[string]any, finish any) map[string]any {
	return map[string]any{"choices": []any{map[string]any{"index": 0, "delta": d, "finish_reason": finish}}}
}

func usage(in, out int) map[string]any {
	return map[string]any{"usage": map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out}}
}

func toolDelta(index int, id, name, args string) map[string]any {
	fn := map[string]any{"arguments": args}
	if name != "" {
		fn["name"] = name
	}
	tc := map[string]any{"index": index, "function": fn}
	if id != "" {
		tc["id"], tc["type"] = id, "function"
	}
	return delta(map[string]any{"tool_calls": []any{tc}}, nil)
}

func TestOpenAIStreamsText(t *testing.T) {
	var body map[string]any
	client := streamAPI(t, &body,
		delta(map[string]any{"role": "assistant", "content": "Your 7 iron "}, nil),
		delta(map[string]any{"content": "carries 150 yards."}, nil),
		delta(map[string]any{}, "stop"),
		usage(1_000_000, 100_000),
	)
	model := chat.NewOpenAI(client, "", coach.Price{InputPerM: 0.10, OutputPerM: 0.50})

	var streamed []string
	msg, err := model.Step(context.Background(), chat.Request{
		System:   "be brief",
		Messages: []chat.Message{{Role: chat.RoleUser, Text: "7i?"}},
	}, func(s string) { streamed = append(streamed, s) })
	if err != nil {
		t.Fatal(err)
	}
	if msg.Text != "Your 7 iron carries 150 yards." || len(streamed) != 2 {
		t.Errorf("text = %q, streamed %q", msg.Text, streamed)
	}
	// 1M input at $0.10 plus 0.1M output at $0.50.
	if c := msg.Call; c.Model != "test-model-2026" || c.InputTokens != 1_000_000 || c.CostUSD < 0.1499 || c.CostUSD > 0.1501 {
		t.Errorf("call = %+v, want the answering model and $0.15", c)
	}
	if body["model"] != coach.DefaultModel || body["stream"] != true {
		t.Errorf("request model %v stream %v", body["model"], body["stream"])
	}
	if _, ok := body["tools"]; ok {
		t.Error("tools sent although none were offered")
	}
}

func TestOpenAIAssemblesToolCalls(t *testing.T) {
	var body map[string]any
	// Two calls, their argument JSON split across chunks and interleaved,
	// the way parallel tool calls stream.
	client := streamAPI(t, &body,
		toolDelta(0, "call_a", "list_sessions", `{"since":`),
		toolDelta(1, "call_b", "get_club_stats", `{"club":"7i",`),
		toolDelta(0, "", "", `null,"until":null,"limit":3}`),
		toolDelta(1, "", "", `"session_id":null,"since":null,"until":null}`),
		delta(map[string]any{}, "tool_calls"),
		usage(500, 40),
	)
	model := chat.NewOpenAI(client, "some-model", coach.Price{})
	history := []chat.Message{
		{Role: chat.RoleUser, Text: "q1"},
		{Role: chat.RoleAssistant, ToolCalls: []chat.ToolCall{{ID: "old", Name: "get_shots", Args: json.RawMessage(`{"session_id":"x","club":null}`)}}},
		{Role: chat.RoleTool, ToolCallID: "old", Text: `{"shots":[]}`},
		{Role: chat.RoleAssistant, Text: "No shots."},
		{Role: chat.RoleUser, Text: "q2"},
	}
	msg, err := model.Step(context.Background(), chat.Request{
		System: "s", Messages: history, Tools: chat.NewTools(nil).Specs(),
	}, func(string) {})
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.ToolCalls) != 2 {
		t.Fatalf("tool calls = %+v, want 2", msg.ToolCalls)
	}
	a, b := msg.ToolCalls[0], msg.ToolCalls[1]
	if a.ID != "call_a" || a.Name != "list_sessions" || string(a.Args) != `{"since":null,"until":null,"limit":3}` {
		t.Errorf("first call = %+v", a)
	}
	if b.ID != "call_b" || b.Name != "get_club_stats" || !json.Valid(b.Args) {
		t.Errorf("second call = %+v", b)
	}
	if msg.Call.CostUSD != 0 {
		t.Errorf("cost = %v without a price, want 0", msg.Call.CostUSD)
	}

	// The request carries the history in the provider's shape and the
	// tools in strict mode.
	msgs := body["messages"].([]any)
	if len(msgs) != 6 || msgs[0].(map[string]any)["role"] != "system" {
		t.Fatalf("messages = %v", msgs)
	}
	asst := msgs[2].(map[string]any)
	tc := asst["tool_calls"].([]any)[0].(map[string]any)
	if tc["id"] != "old" || tc["function"].(map[string]any)["name"] != "get_shots" {
		t.Errorf("assistant tool call = %v", tc)
	}
	if tool := msgs[3].(map[string]any); tool["role"] != "tool" || tool["tool_call_id"] != "old" {
		t.Errorf("tool message = %v", tool)
	}
	tools := body["tools"].([]any)
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	// The real API rejects tools on a reasoning model unless reasoning is off.
	if body["reasoning_effort"] != "none" {
		t.Errorf("reasoning_effort = %v, want none", body["reasoning_effort"])
	}
	if len(tools) != 5 || fn["strict"] != true || body["parallel_tool_calls"] != true {
		t.Errorf("tools = %d, strict %v, parallel %v", len(tools), fn["strict"], body["parallel_tool_calls"])
	}
}

func TestOpenAIFailures(t *testing.T) {
	t.Run("cut off by the token limit", func(t *testing.T) {
		var body map[string]any
		client := streamAPI(t, &body,
			toolDelta(0, "call_a", "get_shots", `{"session_`),
			delta(map[string]any{}, "length"),
		)
		_, err := chat.NewOpenAI(client, "m", coach.Price{}).Step(context.Background(), chat.Request{}, func(string) {})
		if !errors.Is(err, chat.ErrTruncated) {
			t.Fatalf("err = %v, want ErrTruncated", err)
		}
	})

	t.Run("content filter becomes a polite reply", func(t *testing.T) {
		var body map[string]any
		client := streamAPI(t, &body, delta(map[string]any{}, "content_filter"))
		var streamed strings.Builder
		msg, err := chat.NewOpenAI(client, "m", coach.Price{}).Step(context.Background(), chat.Request{}, func(s string) { streamed.WriteString(s) })
		if err != nil || msg.Text == "" || streamed.String() != msg.Text {
			t.Fatalf("msg = %+v, err = %v, streamed %q", msg, err, streamed.String())
		}
	})

	t.Run("stream that never finishes", func(t *testing.T) {
		var body map[string]any
		client := streamAPI(t, &body, delta(map[string]any{"content": "Your 7"}, nil))
		if _, err := chat.NewOpenAI(client, "m", coach.Price{}).Step(context.Background(), chat.Request{}, func(string) {}); err == nil {
			t.Fatal("err = nil, want an error for a stream without a finish reason")
		}
	})
}
