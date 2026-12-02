package coach_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/berkegenckaya/shotline/internal/coach"
)

func ptr(v float64) *float64 { return &v }

// Distances chosen to be whole yards: 137.16 m = 150 yd, 4.572 m = 5 yd.
func input() coach.Input {
	return coach.Input{
		Handedness: "right",
		Session: []coach.ClubLine{
			{Club: "7i", Shots: 8, CarryAvgM: 137.16, CarryP10M: 128.016, CarryP90M: 146.304,
				LateralAvgM: -4.572, LateralStdM: ptr(9.144), BallSpeedAvgMps: 53.6448, SmashAvg: ptr(1.33)},
			{Club: "pw", Shots: 6, CarryAvgM: 109.728, CarryP10M: 105.156, CarryP90M: 114.3,
				LateralAvgM: 0.9144, LateralStdM: ptr(2.7432), BallSpeedAvgMps: 44.704},
			{Club: "dr", Shots: 1, CarryAvgM: 210.312, CarryP10M: 210.312, CarryP90M: 210.312,
				LateralAvgM: 0, BallSpeedAvgMps: 67.056},
		},
	}
}

func valid() coach.Summary {
	return coach.Summary{
		Headline:  "Solid wedges, a wandering 7 iron.",
		Strengths: []coach.Note{{Club: "pw", Note: "Your wedge landed within 3 yards of the line."}},
		Focus:     []coach.Drill{{Club: "7i", Issue: "10 yards of spread.", Drill: "Gate drill."}},
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		change func(*coach.Summary)
		want   string // part of the error; empty means valid
	}{
		{"valid", func(*coach.Summary) {}, ""},
		{"empty headline", func(s *coach.Summary) { s.Headline = "  " }, "headline is empty"},
		{"long headline", func(s *coach.Summary) { s.Headline = strings.Repeat("a", 161) }, "headline is longer"},
		{"club not hit", func(s *coach.Summary) { s.Strengths[0].Club = "sw" }, `club "sw", which was not hit`},
		{"no strengths", func(s *coach.Summary) { s.Strengths = nil }, "strengths has 0 items"},
		{"too many focus items", func(s *coach.Summary) {
			d := s.Focus[0]
			s.Focus = []coach.Drill{d, {Club: "pw", Issue: "x", Drill: "y"}, {Club: "dr", Issue: "x", Drill: "y"}}
		}, "focus has 3 items"},
		{"same club twice in focus", func(s *coach.Summary) {
			s.Focus = append(s.Focus, s.Focus[0])
		}, `repeats club "7i"`},
		{"empty drill", func(s *coach.Summary) { s.Focus[0].Drill = "" }, "focus[0].drill is empty"},
		{"drill repeats the issue", func(s *coach.Summary) {
			s.Focus[0].Drill = s.Focus[0].Issue + " " + s.Focus[0].Drill
		}, "focus[0].drill repeats the issue"},
		{"length counts characters, not bytes", func(s *coach.Summary) {
			s.Headline = strings.Repeat("ğ", 160) // 320 bytes, 160 characters
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := valid()
			tt.change(&s)
			err := s.Validate(input())
			if tt.want == "" {
				if err != nil {
					t.Fatalf("want valid, got %v", err)
				}
				return
			}
			if !errors.Is(err, coach.ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("want ErrInvalid containing %q, got %v", tt.want, err)
			}
		})
	}
}

// The schema and the Summary struct are written separately; this test
// fails as soon as a field is added to one and not the other.
func TestSchemaMatchesSummary(t *testing.T) {
	schema := coach.Schema(input())

	data, err := json.Marshal(valid())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}

	checkObject(t, "summary", schema, doc)
	props := schema["properties"].(map[string]any)
	for _, list := range []string{"strengths", "focus"} {
		items := props[list].(map[string]any)["items"].(map[string]any)
		checkObject(t, list, items, doc[list].([]any)[0].(map[string]any))
		club := items["properties"].(map[string]any)["club"].(map[string]any)
		if got := club["enum"]; !slices.Equal(got.([]string), []string{"7i", "pw", "dr"}) {
			t.Errorf("%s club enum = %v, want this session's clubs", list, got)
		}
	}
}

func checkObject(t *testing.T, name string, schema, doc map[string]any) {
	t.Helper()
	var fields []string
	for k := range doc {
		fields = append(fields, k)
	}
	slices.Sort(fields)
	if got := schema["required"].([]string); !slices.Equal(got, fields) {
		t.Errorf("%s: schema requires %v, struct has %v", name, got, fields)
	}
	if schema["additionalProperties"] != false {
		t.Errorf("%s: additionalProperties must be false", name)
	}
}

func TestUserPrompt(t *testing.T) {
	p := coach.UserPrompt(input())
	for _, want := range []string{
		"right-handed. This session: 15 shots.",
		"7i | 7 iron | 8 | 150 | 140-160 | 5 L | 10 | 120 | 1.33", // converted to yards and mph
		"pw | Pitching wedge | 6 | 120 | 115-125 | 1 R | 3 | 100 | n/a",
		"dr | Driver | 1 | 230 | 230-230 | 0 | n/a", // one shot: no spread
		"No earlier sessions.",
	} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt is missing %q\n%s", want, p)
		}
	}
}

func TestFake(t *testing.T) {
	in := input()
	res, err := coach.Fake{}.Summarize(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if err := res.Summary.Validate(in); err != nil {
		t.Fatalf("fake output must pass validation: %v", err)
	}
	// The driver was hit once, so it has no spread and is not "straightest".
	if got := res.Summary.Strengths[0].Club; got != "pw" {
		t.Errorf("strength = %s, want pw (smallest measured spread)", got)
	}
	if got := res.Summary.Focus[0].Club; got != "7i" {
		t.Errorf("focus = %s, want 7i (largest spread)", got)
	}
	if res.PromptVersion != coach.PromptVersion || res.Model != "fake" {
		t.Errorf("result metadata = %q %q", res.Model, res.PromptVersion)
	}
}
