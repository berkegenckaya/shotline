package chat

import (
	"context"
	"errors"
	"slices"
	"sync"
)

// Scripted is a Model that plays back a script, for tests. Each Step
// returns the next Reply and records the Request it was given, so a test
// can drive the loop through tool calls, limits and failures and then
// check what the model was shown.
type Scripted struct {
	mu       sync.Mutex
	replies  []Reply
	requests []Request
}

// Reply is one scripted model call.
type Reply struct {
	Message Message
	Err     error // returned instead of Message
	Hang    bool  // wait until the call's context ends, like a stuck provider
}

// Say is a reply in text that cost costUSD.
func Say(text string, costUSD float64) Reply {
	return Reply{Message: Message{Text: text, Call: &Call{Model: "scripted", CostUSD: costUSD}}}
}

// CallTools is a reply asking for calls that cost costUSD.
func CallTools(costUSD float64, calls ...ToolCall) Reply {
	return Reply{Message: Message{ToolCalls: calls, Call: &Call{Model: "scripted", CostUSD: costUSD}}}
}

// ErrScriptDone is returned once every reply has been played.
var ErrScriptDone = errors.New("scripted model: no replies left")

// NewScripted returns a model that answers with replies, in order.
func NewScripted(replies ...Reply) *Scripted {
	return &Scripted{replies: replies}
}

// Step implements Model. Text is streamed in two pieces, so callers see
// streaming the way a real model does it.
func (s *Scripted) Step(ctx context.Context, req Request, onText func(string)) (Message, error) {
	s.mu.Lock()
	req.Messages = slices.Clone(req.Messages)
	s.requests = append(s.requests, req)
	if len(s.replies) == 0 {
		s.mu.Unlock()
		return Message{}, ErrScriptDone
	}
	r := s.replies[0]
	s.replies = s.replies[1:]
	s.mu.Unlock()

	switch {
	case r.Hang:
		<-ctx.Done()
		return Message{}, ctx.Err()
	case r.Err != nil:
		return Message{}, r.Err
	}
	if t := []rune(r.Message.Text); len(t) > 0 {
		// Split on runes, not bytes, so a multi-byte letter stays whole.
		onText(string(t[:len(t)/2]))
		onText(string(t[len(t)/2:]))
	}
	return r.Message, nil
}

// Requests returns every request made so far.
func (s *Scripted) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}
