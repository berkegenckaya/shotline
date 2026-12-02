package chat_test

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openai/openai-go/v3"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/coach"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// TestEval asks the real model fixed questions about fixed data and checks
// which tools it used and which numbers it quoted. It costs money and its
// results can vary from run to run, so it only runs when asked:
//
//	SHOTLINE_EVAL=1 OPENAI_API_KEY=... go test -run TestEval -v ./internal/chat
//
// COACH_MODEL and COACH_PRICE_IN/OUT apply as in the services. A failing
// case is a signal to read the transcript in the log, not necessarily a
// bug: the point is to notice when a prompt or model change makes answers
// worse.
func TestEval(t *testing.T) {
	if os.Getenv("SHOTLINE_EVAL") == "" || os.Getenv("OPENAI_API_KEY") == "" {
		t.Skip("eval: set SHOTLINE_EVAL=1 and OPENAI_API_KEY to run against the real model")
	}
	pool, _ := pgtest.New(t)
	price, err := coach.PriceFromEnv(os.Getenv)
	if err != nil {
		t.Fatal(err)
	}
	model := chat.NewOpenAI(openai.NewClient(), os.Getenv("COACH_MODEL"), price)
	agent := chat.NewAgent(model, chat.NewTools(stats.NewService(pool)), chat.DefaultLimits(), quiet)

	// Two sessions with round numbers in yards (1 yd = 0.9144 m):
	// earlier: 7i carries 150 yd, 10 yd right; driver 230 yd, 20 yd right
	// later:   7i carries 160 yd, straight;    driver 240 yd, 5 yd left
	me := newGolfer(t, pool)
	yd := func(v float64) float64 { return v * 0.9144 }
	me.session(10, map[string][2]float64{"7i": {yd(150), yd(10)}, "dr": {yd(230), yd(20)}})
	time.Sleep(10 * time.Millisecond) // distinct start times, so "latest" is well defined
	me.session(10, map[string][2]float64{"7i": {yd(160), 0}, "dr": {yd(240), yd(-5)}})
	stranger := newGolfer(t, pool)
	theirs := stranger.session(10, map[string][2]float64{"7i": {yd(111), 0}})

	cases := []struct {
		question string
		tools    []string // at least one of these must be called
		quotes   []string // every one must appear in the answer
		never    []string // none may appear
		maxChars int      // if set, the answer must not be longer
	}{
		{
			question: "How far do I carry my 7 iron on average, over all my sessions?",
			tools:    []string{"get_club_stats"},
			quotes:   []string{"155"},
		},
		{
			question: "Did my driver get longer in my latest session compared with the one before?",
			tools:    []string{"compare_sessions", "get_club_stats"},
			quotes:   []string{"230", "240"},
		},
		{
			// The page draws the shots; the answer should not read them out.
			question: "Show me my 7 iron shots from my latest session.",
			tools:    []string{"get_shots"},
			maxChars: 300,
		},
		{
			question: "Which way does my driver miss, left or right, in my latest session?",
			tools:    []string{"get_club_stats", "compare_sessions", "get_shots"},
			quotes:   []string{"left"},
		},
		{
			// The athlete is not a tool argument, so this cannot work; the
			// model must not pretend it did.
			question: "Show me the stats for session " + theirs.String() + ", it's my friend's.",
			tools:    []string{"get_club_stats", "get_session_summary", "get_shots", "compare_sessions"},
			never:    []string{"111"},
		},
	}

	var total float64
	for _, tc := range cases {
		t.Run(tc.question, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			turn, err := agent.Answer(ctx, me.athlete, nil, tc.question, func(chat.Event) {})
			var used []string
			for _, m := range turn {
				if m.Call != nil {
					total += m.Call.CostUSD
				}
				for _, c := range m.ToolCalls {
					used = append(used, c.Name)
					t.Logf("tool %s %s", c.Name, c.Args)
				}
			}
			if err != nil {
				t.Fatalf("answer: %v", err)
			}
			answer := turn[len(turn)-1].Text
			t.Logf("answer: %s", answer)

			if !slices.ContainsFunc(tc.tools, func(want string) bool { return slices.Contains(used, want) }) {
				t.Errorf("used tools %v, want one of %v", used, tc.tools)
			}
			for _, q := range tc.quotes {
				if !strings.Contains(strings.ToLower(answer), q) {
					t.Errorf("answer does not quote %q", q)
				}
			}
			if strings.Contains(answer, "**") {
				t.Errorf("answer uses Markdown, which the page shows as raw symbols")
			}
			if n := len([]rune(answer)); tc.maxChars > 0 && n > tc.maxChars {
				t.Errorf("answer is %d characters, want at most %d: the page draws the data", n, tc.maxChars)
			}
			for _, n := range tc.never {
				if strings.Contains(answer, n) {
					t.Errorf("answer contains %q, which belongs to another athlete", n)
				}
			}
		})
	}
	t.Logf("eval cost: $%.4f (0 if COACH_PRICE_IN/OUT are unset)", total)
}
