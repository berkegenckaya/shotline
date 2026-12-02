package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/openai/openai-go/v3"
	"github.com/openai/openai-go/v3/shared"

	"github.com/berkegenckaya/shotline/internal/coach"
)

// ErrTruncated means the model ran out of output tokens mid-reply; its tool
// calls, if any, cannot be trusted to be complete.
var ErrTruncated = errors.New("model reply was cut off")

// OpenAI is a Model backed by the streaming Chat Completions API.
type OpenAI struct {
	client openai.Client
	model  string
	price  coach.Price
}

// NewOpenAI returns a Model that asks model through client; an empty model
// means coach.DefaultModel. A zero price records every call as free, which
// also switches off the per-answer cost limit.
func NewOpenAI(client openai.Client, model string, price coach.Price) *OpenAI {
	if model == "" {
		model = coach.DefaultModel
	}
	return &OpenAI{client: client, model: model, price: price}
}

// Step implements Model. It streams the reply: text deltas go to onText
// as they arrive, tool-call fragments are put back together by index, and
// usage comes in a last chunk of its own.
func (o *OpenAI) Step(ctx context.Context, req Request, onText func(string)) (Message, error) {
	params := openai.ChatCompletionNewParams{
		Model:    o.model,
		Messages: toOpenAI(req),
		// Usage is only sent while streaming when asked for.
		StreamOptions: openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)},
		// The Chat Completions API refuses function tools on reasoning
		// models unless reasoning is off ("Function tools with
		// reasoning_effort are not supported"). The coach looks numbers up
		// rather than working them out, so it loses little.
		ReasoningEffort:     shared.ReasoningEffortNone,
		MaxCompletionTokens: openai.Int(4000),
	}
	for _, t := range req.Tools {
		params.Tools = append(params.Tools, openai.ChatCompletionFunctionTool(shared.FunctionDefinitionParam{
			Name:        t.Name,
			Description: openai.String(t.Description),
			Parameters:  shared.FunctionParameters(t.Parameters),
			Strict:      openai.Bool(true),
		}))
	}
	if len(params.Tools) > 0 {
		params.ParallelToolCalls = openai.Bool(true)
	}

	stream := o.client.Chat.Completions.NewStreaming(ctx, params)
	defer func() { _ = stream.Close() }()

	var (
		text    strings.Builder
		refusal strings.Builder
		calls   []ToolCall // indexed by the call's position in the reply
		args    []string   // their argument JSON, as it arrives in pieces
		finish  string
		call    = Call{Model: o.model}
	)
	for stream.Next() {
		chunk := stream.Current()
		if chunk.Model != "" {
			call.Model = chunk.Model // the exact snapshot that answered
		}
		if chunk.Usage.PromptTokens > 0 || chunk.Usage.CompletionTokens > 0 {
			call.InputTokens, call.OutputTokens = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
		}
		for _, choice := range chunk.Choices {
			if choice.Index != 0 {
				continue // we ask for one choice
			}
			d := choice.Delta
			if d.Content != "" {
				text.WriteString(d.Content)
				onText(d.Content)
			}
			refusal.WriteString(d.Refusal)
			for _, tc := range d.ToolCalls {
				i := int(tc.Index)
				if i < 0 || i > 64 {
					return Message{}, fmt.Errorf("openai: tool call index %d out of range", i)
				}
				for len(calls) <= i {
					calls = append(calls, ToolCall{})
					// Not a []strings.Builder: growing the slice copies its
					// elements, and a Builder panics once copied.
					args = append(args, "")
				}
				// The id and name arrive once, the arguments in pieces.
				if tc.ID != "" {
					calls[i].ID = tc.ID
				}
				if tc.Function.Name != "" {
					calls[i].Name = tc.Function.Name
				}
				args[i] += tc.Function.Arguments
			}
			if choice.FinishReason != "" {
				finish = choice.FinishReason
			}
		}
	}
	if err := stream.Err(); err != nil {
		return Message{}, fmt.Errorf("openai: %w", err)
	}

	call.CostUSD = (float64(call.InputTokens)*o.price.InputPerM + float64(call.OutputTokens)*o.price.OutputPerM) / 1e6
	msg := Message{Role: RoleAssistant, Text: text.String(), Call: &call}

	switch finish {
	case "stop", "tool_calls":
	case "content_filter":
		msg.Text = "I can't help with that one. Ask me about your sessions or clubs."
		onText(msg.Text)
		return msg, nil
	case "length":
		return Message{}, ErrTruncated
	default:
		return Message{}, fmt.Errorf("openai: stream ended with finish reason %q", finish)
	}
	if r := refusal.String(); r != "" && msg.Text == "" {
		msg.Text = r
		onText(r)
	}
	for i := range calls {
		calls[i].Args = []byte(args[i])
		if calls[i].ID == "" || calls[i].Name == "" {
			return Message{}, fmt.Errorf("openai: tool call %d arrived without an id or name", i)
		}
	}
	msg.ToolCalls = calls
	return msg, nil
}

// toOpenAI translates the conversation into request messages.
func toOpenAI(req Request) []openai.ChatCompletionMessageParamUnion {
	out := make([]openai.ChatCompletionMessageParamUnion, 0, len(req.Messages)+1)
	out = append(out, openai.SystemMessage(req.System))
	for _, m := range req.Messages {
		switch m.Role {
		case RoleUser:
			out = append(out, openai.UserMessage(m.Text))
		case RoleTool:
			out = append(out, openai.ToolMessage(m.Text, m.ToolCallID))
		case RoleAssistant:
			a := openai.ChatCompletionAssistantMessageParam{}
			if m.Text != "" {
				a.Content.OfString = openai.String(m.Text)
			}
			for _, c := range m.ToolCalls {
				a.ToolCalls = append(a.ToolCalls, openai.ChatCompletionMessageToolCallUnionParam{
					OfFunction: &openai.ChatCompletionMessageFunctionToolCallParam{
						ID: c.ID,
						Function: openai.ChatCompletionMessageFunctionToolCallFunctionParam{
							Name: c.Name, Arguments: string(c.Args),
						},
					},
				})
			}
			out = append(out, openai.ChatCompletionMessageParamUnion{OfAssistant: &a})
		}
	}
	return out
}
