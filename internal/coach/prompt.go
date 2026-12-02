package coach

import (
	_ "embed"
	"fmt"
	"math"
	"strings"

	"github.com/berkegenckaya/shotline/internal/units"
)

// PromptVersion is stored with every summary, so a summary can always be
// traced back to the instructions that produced it. A change to the prompt
// is a new file and a new version, never an edit to an old one.
const PromptVersion = "v2"

//go:embed prompts/v2.md
var systemPrompt string

// SystemPrompt returns the instructions for PromptVersion.
func SystemPrompt() string { return systemPrompt }

// clubNames matches the names on the watch page.
var clubNames = map[string]string{
	"dr": "Driver", "3w": "3 wood", "5w": "5 wood", "hy": "Hybrid",
	"3i": "3 iron", "4i": "4 iron", "5i": "5 iron", "6i": "6 iron",
	"7i": "7 iron", "8i": "8 iron", "9i": "9 iron",
	"pw": "Pitching wedge", "gw": "Gap wedge", "sw": "Sand wedge", "lw": "Lob wedge",
}

// ClubName returns the display name of a club code.
func ClubName(code string) string {
	if n, ok := clubNames[code]; ok {
		return n
	}
	return code
}

// UserPrompt renders the session as the table the system prompt describes.
// The club code comes first on each line because the answer must use codes.
func UserPrompt(in Input) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Golfer: %s-handed. This session: %d shots.\n\n", in.Handedness, in.Shots())
	b.WriteString("This session\n")
	table(&b, in.Session)
	if len(in.History) > 0 {
		b.WriteString("\nEarlier sessions, same clubs\n")
		table(&b, in.History)
	} else {
		b.WriteString("\nNo earlier sessions.\n")
	}
	b.WriteString("\nAnswer with club codes (the first column) in the club fields.\n")
	return b.String()
}

func table(b *strings.Builder, lines []ClubLine) {
	b.WriteString("club | name | shots | carry avg | carry range | offline | spread | ball speed mph | smash\n")
	for _, c := range lines {
		spread, smash := "n/a", "n/a"
		if c.LateralStdM != nil {
			spread = fmt.Sprintf("%.0f", yd(*c.LateralStdM))
		}
		if c.SmashAvg != nil {
			smash = fmt.Sprintf("%.2f", *c.SmashAvg)
		}
		fmt.Fprintf(b, "%s | %s | %d | %.0f | %.0f-%.0f | %s | %s | %.0f | %s\n",
			c.Club, ClubName(c.Club), c.Shots,
			yd(c.CarryAvgM), yd(c.CarryP10M), yd(c.CarryP90M),
			offline(c.LateralAvgM), spread, units.MpsToMph(c.BallSpeedAvgMps), smash)
	}
}

func yd(m float64) float64 { return units.MetresToYards(m) }

func offline(m float64) string {
	v := math.Round(yd(m))
	switch {
	case v > 0:
		return fmt.Sprintf("%.0f R", v)
	case v < 0:
		return fmt.Sprintf("%.0f L", -v)
	default:
		return "0"
	}
}
