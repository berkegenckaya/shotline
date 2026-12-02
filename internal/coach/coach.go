// Package coach turns the numbers of one practice session into a short
// coaching summary.
//
// The package does not know which model writes the summary. A Coach takes
// an Input and returns a Summary; the processor then checks the Summary with
// Validate before storing it, whichever Coach produced it. Model output is
// treated like any other untrusted input.
package coach

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// MinShots is the fewest processed shots a session needs for a summary.
// Below that there is too little data to say anything honest.
const MinShots = 10

// Limits checked by Validate. Structured outputs guarantee the shape of the
// JSON but cannot express lengths or counts, so those are enforced here.
const (
	maxHeadline  = 160
	maxText      = 300
	maxStrengths = 2
	maxFocus     = 2
)

// ClubLine summarises one club's shots. Distances are in metres, speeds in
// metres per second, as stored; conversion happens when the prompt is built.
type ClubLine struct {
	Club            string   // device code, e.g. "7i"
	Shots           int      // shots with metrics
	CarryAvgM       float64  //
	CarryP10M       float64  // a short shot for this club
	CarryP90M       float64  // a long shot for this club
	LateralAvgM     float64  // average landing offset; positive is right
	LateralStdM     *float64 // nil with a single shot
	BallSpeedAvgMps float64  //
	SmashAvg        *float64 // nil when the device did not measure club speed
}

// Input is what a Coach sees: this session per club and, for comparison,
// the athlete's earlier sessions with the same clubs.
type Input struct {
	Handedness string     // "right" or "left"
	Session    []ClubLine // ordered by average carry, longest first
	History    []ClubLine // may be empty for a new athlete
}

// Clubs returns the club codes hit in this session.
func (in Input) Clubs() []string {
	out := make([]string, 0, len(in.Session))
	for _, c := range in.Session {
		out = append(out, c.Club)
	}
	return out
}

// Shots returns the number of processed shots in this session.
func (in Input) Shots() int {
	n := 0
	for _, c := range in.Session {
		n += c.Shots
	}
	return n
}

// Summary is the coaching output stored with the session.
type Summary struct {
	Headline  string  `json:"headline"`
	Strengths []Note  `json:"strengths"`
	Focus     []Drill `json:"focus"`
}

// Note is something that went well with one club.
type Note struct {
	Club string `json:"club"`
	Note string `json:"note"`
}

// Drill is something to work on with one club, and how.
type Drill struct {
	Club  string `json:"club"`
	Issue string `json:"issue"`
	Drill string `json:"drill"`
}

// Usage records what one call cost.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
	CostUSD      float64
	PriceKnown   bool // false: CostUSD is 0 because no price was configured
	Latency      time.Duration
}

// Result is a Summary plus where it came from.
type Result struct {
	Summary       Summary
	Model         string // the model that actually answered
	PromptVersion string
	Usage         Usage
}

// Coach writes a summary for one session.
type Coach interface {
	Summarize(ctx context.Context, in Input) (Result, error)
}

// ErrInvalid wraps every reason Validate rejects a summary.
var ErrInvalid = errors.New("invalid coaching summary")

// Validate checks a summary against the session it describes: every field
// filled in and within its length, and every club one that was actually hit.
func (s Summary) Validate(in Input) error {
	var problems []string
	bad := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}
	text := func(field, v string, maxLen int) {
		switch v = strings.TrimSpace(v); {
		case v == "":
			bad("%s is empty", field)
		case len([]rune(v)) > maxLen:
			bad("%s is longer than %d characters", field, maxLen)
		}
	}
	clubs := in.Clubs()
	club := func(field, c string) {
		if !slices.Contains(clubs, c) {
			bad("%s names club %q, which was not hit in this session", field, c)
		}
	}

	text("headline", s.Headline, maxHeadline)
	if n := len(s.Strengths); n < 1 || n > maxStrengths {
		bad("strengths has %d items, want 1 to %d", n, maxStrengths)
	}
	for i, n := range s.Strengths {
		club(fmt.Sprintf("strengths[%d]", i), n.Club)
		text(fmt.Sprintf("strengths[%d].note", i), n.Note, maxText)
	}
	if n := len(s.Focus); n < 1 || n > maxFocus {
		bad("focus has %d items, want 1 to %d", n, maxFocus)
	}
	seen := map[string]bool{}
	for i, d := range s.Focus {
		field := fmt.Sprintf("focus[%d]", i)
		club(field, d.Club)
		if seen[d.Club] {
			bad("%s repeats club %q", field, d.Club)
		}
		seen[d.Club] = true
		text(field+".issue", d.Issue, maxText)
		text(field+".drill", d.Drill, maxText)
		// Seen from the real model: the drill restating the issue word for
		// word, which reads twice on the card.
		if issue := strings.TrimSpace(d.Issue); issue != "" && strings.Contains(d.Drill, issue) {
			bad("%s.drill repeats the issue", field)
		}
	}

	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalid, strings.Join(problems, "; "))
	}
	return nil
}

// Schema is the JSON schema the model's answer must follow. The club fields
// are limited to the clubs of this session, so the model cannot name a club
// that was not hit; Validate checks the same thing again on our side.
func Schema(in Input) map[string]any {
	club := map[string]any{"type": "string", "enum": in.Clubs()}
	str := map[string]any{"type": "string"}
	object := func(props map[string]any) map[string]any {
		required := make([]string, 0, len(props))
		for k := range props {
			required = append(required, k)
		}
		slices.Sort(required) // stable output keeps the schema cacheable
		return map[string]any{
			"type":                 "object",
			"properties":           props,
			"required":             required,
			"additionalProperties": false,
		}
	}
	return object(map[string]any{
		"headline": str,
		"strengths": map[string]any{
			"type":  "array",
			"items": object(map[string]any{"club": club, "note": str}),
		},
		"focus": map[string]any{
			"type":  "array",
			"items": object(map[string]any{"club": club, "issue": str, "drill": str}),
		},
	})
}
