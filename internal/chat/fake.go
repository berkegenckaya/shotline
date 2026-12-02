package chat

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Fake is a Model for running locally without a provider. It does not
// read the question: it always looks up the athlete's club stats, then
// reports the longest and the straightest club. Enough to see the whole
// path (tool call, stream, history) work end to end.
type Fake struct{}

const fakeArgs = `{"club":null,"session_id":null,"since":null,"until":null}`

// Step implements Model.
func (Fake) Step(_ context.Context, req Request, onText func(string)) (Message, error) {
	msg := Message{Role: RoleAssistant, Call: &Call{Model: "fake"}}
	var last Message
	if n := len(req.Messages); n > 0 {
		last = req.Messages[n-1]
	}
	switch {
	case last.Role == RoleUser && len(req.Tools) > 0:
		msg.ToolCalls = []ToolCall{{ID: fmt.Sprintf("fake-%d", len(req.Messages)), Name: "get_club_stats", Args: json.RawMessage(fakeArgs)}}
		return msg, nil
	case last.Role == RoleTool:
		msg.Text = fakeReport(last.Text)
	default:
		msg.Text = "I am the offline coach, so I can only report your club numbers. Set OPENAI_API_KEY for real answers."
	}
	// Stream word by word, like a real model would.
	words := strings.SplitAfter(msg.Text, " ")
	for _, w := range words {
		onText(w)
	}
	return msg, nil
}

func fakeReport(result string) string {
	var r struct {
		Clubs []clubOut `json:"clubs"`
	}
	if err := json.Unmarshal([]byte(result), &r); err != nil || len(r.Clubs) == 0 {
		return "I could not find any processed shots yet. Hit a few balls and ask again."
	}
	longest, straightest := r.Clubs[0], r.Clubs[0]
	for _, c := range r.Clubs[1:] {
		if c.CarryAvgYd > longest.CarryAvgYd {
			longest = c
		}
		if spread(c) < spread(straightest) {
			straightest = c
		}
	}
	return fmt.Sprintf("(Offline coach) Across %d clubs, your %s carries farthest at %.0f yards on average, "+
		"and your %s is the straightest. Set OPENAI_API_KEY for real answers.",
		len(r.Clubs), longest.Name, longest.CarryAvgYd, straightest.Name)
}

// spread ranks clubs without a measurable spread last.
func spread(c clubOut) float64 {
	if c.OfflineSpreadYd == nil {
		return 1e9
	}
	return *c.OfflineSpreadYd
}
