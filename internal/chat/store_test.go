package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
	"github.com/berkegenckaya/shotline/internal/platform/postgres/pgtest"
)

func newAthlete(t *testing.T, pool *pgxpool.Pool) uuid.UUID {
	t.Helper()
	a, err := db.New(pool).CreateAthlete(context.Background(), db.CreateAthleteParams{Name: "Test Golfer", Handedness: "right"})
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func TestStore(t *testing.T) {
	pool, _ := pgtest.New(t)
	ctx := context.Background()
	store := chat.NewStore(pool)
	athlete := newAthlete(t, pool)

	conv, err := store.Create(ctx, athlete)
	if err != nil {
		t.Fatal(err)
	}

	turn := []chat.Message{
		{Role: chat.RoleUser, Text: "How far do I hit my 7 iron?"},
		{Role: chat.RoleAssistant, ToolCalls: []chat.ToolCall{{ID: "c1", Name: "get_club_stats", Args: json.RawMessage(`{"club":"7i"}`)}},
			Call: &chat.Call{Model: "m", InputTokens: 100, OutputTokens: 10, CostUSD: 0.001}},
		{Role: chat.RoleTool, ToolCallID: "c1", Text: `{"carry_avg_yd":150}`},
		{Role: chat.RoleAssistant, Text: "About 150 yards.", Call: &chat.Call{Model: "m", InputTokens: 150, OutputTokens: 8, CostUSD: 0.002}},
	}

	t.Run("a turn round-trips", func(t *testing.T) {
		if err := store.Append(ctx, conv, 0, turn); err != nil {
			t.Fatal(err)
		}
		got, err := store.Load(ctx, athlete, conv)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(turn) {
			t.Fatalf("loaded %d messages, want %d", len(got), len(turn))
		}
		// jsonb normalises whitespace, so compare the arguments' value, not bytes.
		var args struct{ Club string }
		call := got[1].ToolCalls[0]
		if err := json.Unmarshal(call.Args, &args); err != nil || call.Name != "get_club_stats" || args.Club != "7i" {
			t.Errorf("tool call = %+v (%v)", call, err)
		}
		if got[2].ToolCallID != "c1" || got[3].Text != "About 150 yards." {
			t.Errorf("messages = %+v", got)
		}
		if c := got[3].Call; c == nil || c.InputTokens != 150 || c.CostUSD != 0.002 {
			t.Errorf("call = %+v", c)
		}
		if got[0].Call != nil {
			t.Errorf("user message has a call: %+v", got[0].Call)
		}
	})

	t.Run("a turn written from stale history conflicts and writes nothing", func(t *testing.T) {
		late := []chat.Message{{Role: chat.RoleUser, Text: "a"}, {Role: chat.RoleAssistant, Text: "b"}}
		// The conversation has 4 messages; this writer still thinks it has 3.
		if err := store.Append(ctx, conv, 3, late); !errors.Is(err, chat.ErrConflict) {
			t.Fatalf("err = %v, want ErrConflict", err)
		}
		got, _ := store.Load(ctx, athlete, conv)
		if len(got) != len(turn) {
			t.Fatalf("%d messages after a failed append, want %d", len(got), len(turn))
		}
	})

	t.Run("messages cannot be edited or deleted", func(t *testing.T) {
		for _, sql := range []string{
			`UPDATE chat_messages SET content = '{"role":"user","text":"edited"}' WHERE conversation_id = $1`,
			`DELETE FROM chat_messages WHERE conversation_id = $1`,
		} {
			if _, err := pool.Exec(ctx, sql, conv); err == nil {
				t.Errorf("%q succeeded, want the append-only trigger to reject it", sql)
			}
		}
	})

	t.Run("another athlete cannot load the conversation", func(t *testing.T) {
		if _, err := store.Load(ctx, newAthlete(t, pool), conv); !errors.Is(err, chat.ErrConversationNotFound) {
			t.Fatalf("err = %v, want ErrConversationNotFound", err)
		}
	})

	t.Run("usage counts questions and cost across conversations", func(t *testing.T) {
		other, err := store.Create(ctx, athlete)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Append(ctx, other, 0, []chat.Message{
			{Role: chat.RoleUser, Text: "And my driver?"},
			{Role: chat.RoleAssistant, Text: "Let me look.", Call: &chat.Call{Model: "m", CostUSD: 0.004}},
		}); err != nil {
			t.Fatal(err)
		}
		u, err := store.UsageSince(ctx, athlete, time.Now().Add(-time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if u.Questions != 2 || u.CostUSD < 0.00699 || u.CostUSD > 0.00701 {
			t.Errorf("usage = %+v, want 2 questions and $0.007", u)
		}
		if u, _ := store.UsageSince(ctx, athlete, time.Now().Add(time.Hour)); u != (chat.Usage{}) {
			t.Errorf("usage from the future = %+v, want zero", u)
		}
	})
}
