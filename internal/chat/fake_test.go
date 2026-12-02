package chat_test

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/stats"
)

// clubData is stubData with two clubs, so the fake has something to compare.
type clubData struct{ stubData }

func (*clubData) ClubStats(context.Context, uuid.UUID, stats.ClubFilter) ([]stats.ClubStats, error) {
	wide, tight := 9.0, 4.0
	return []stats.ClubStats{
		{Club: "dr", Shots: 10, Carry: stats.Distribution{Avg: 210}, LateralStddev: &wide},
		{Club: "7i", Shots: 10, Carry: stats.Distribution{Avg: 137.16}, LateralStddev: &tight},
	}, nil
}

func TestFakeRunsTheWholeLoop(t *testing.T) {
	var ev events
	turn, err := newAgent(chat.Fake{}, &clubData{}, nil).Answer(context.Background(), uuid.New(), nil, "anything", ev.emit)
	if err != nil {
		t.Fatal(err)
	}
	if got := roles(turn); got != "user,assistant,tool,assistant" {
		t.Fatalf("turn roles = %s", got)
	}
	answer := turn[3].Text
	if !strings.Contains(answer, "Driver carries farthest at 230 yards") || !strings.Contains(answer, "7 iron is the straightest") {
		t.Errorf("answer = %q", answer)
	}
	if ev.text() != answer {
		t.Errorf("streamed %q, want the answer", ev.text())
	}
}
