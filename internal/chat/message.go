// Package chat lets an athlete ask a coach about their own data.
//
// The coach is an agent: a model that answers by calling read-only tools
// over the athlete's sessions and stats, in a loop, until it can reply in
// words. The loop, its limits and the tools live here as ordinary code;
// the model behind it is an interface, so tests drive the loop with a
// scripted fake.
package chat

import (
	"encoding/json"
)

// Role says who wrote a message.
type Role string

// Roles in a conversation.
const (
	RoleUser      Role = "user"      // the athlete's question
	RoleAssistant Role = "assistant" // the model: text, tool calls or both
	RoleTool      Role = "tool"      // the result of one tool call
)

// Message is one entry of a conversation, in a form that does not depend
// on the model provider. It is stored as JSON exactly like this.
type Message struct {
	Role Role   `json:"role"`
	Text string `json:"text,omitempty"`
	// ToolCalls are the tools the model asked for (assistant messages).
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// ToolCallID ties a tool result to the call it answers (tool messages).
	ToolCallID string `json:"tool_call_id,omitempty"`

	// Call is what the model call that wrote this message cost; set only on
	// assistant messages. It is stored in columns of its own, not in the JSON.
	Call *Call `json:"-"`
}

// ToolCall is the model asking to run one tool.
type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Call describes one model call.
type Call struct {
	Model        string
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
}
