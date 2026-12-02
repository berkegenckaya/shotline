package coach

import (
	"context"
	"fmt"
)

// Fake is a deterministic Coach for tests and for running locally without
// a model. It applies two fixed rules: the straightest club is the
// strength, the least straight one is the focus.
type Fake struct{}

// Summarize implements Coach.
func (Fake) Summarize(_ context.Context, in Input) (Result, error) {
	if len(in.Session) == 0 {
		return Result{}, fmt.Errorf("fake coach: session has no clubs")
	}
	// Only clubs hit more than once have a spread to compare.
	measured := make([]ClubLine, 0, len(in.Session))
	for _, c := range in.Session {
		if c.LateralStdM != nil {
			measured = append(measured, c)
		}
	}
	if len(measured) == 0 {
		measured = in.Session
	}
	best, worst := measured[0], measured[0]
	for _, c := range measured[1:] {
		if spread(c) < spread(best) {
			best = c
		}
		if spread(c) > spread(worst) {
			worst = c
		}
	}

	return Result{
		Summary: Summary{
			Headline: fmt.Sprintf("%d shots with %d clubs.", in.Shots(), len(in.Session)),
			Strengths: []Note{{
				Club: best.Club,
				Note: fmt.Sprintf("Your straightest club today: %.0f yd of spread.", yd(spread(best))),
			}},
			Focus: []Drill{{
				Club:  worst.Club,
				Issue: fmt.Sprintf("Your widest club today: %.0f yd of spread.", yd(spread(worst))),
				Drill: "Lay an alignment stick on the target line and hit ten balls, " +
					"counting how many finish within five yards of it.",
			}},
		},
		Model:         "fake",
		PromptVersion: PromptVersion,
		Usage:         Usage{PriceKnown: true}, // it really is free
	}, nil
}

// spread treats a club with a single shot as perfectly straight; with no
// second shot there is no spread to measure.
func spread(c ClubLine) float64 {
	if c.LateralStdM == nil {
		return 0
	}
	return *c.LateralStdM
}
