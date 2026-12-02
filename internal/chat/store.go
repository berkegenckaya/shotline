package chat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/berkegenckaya/shotline/internal/platform/postgres/db"
)

// Store errors.
var (
	ErrConversationNotFound = errors.New("conversation not found")
	// ErrConflict means another turn was written to the conversation since
	// it was loaded. The caller should load it again and retry.
	ErrConflict = errors.New("conversation changed while answering")
)

// Store keeps conversations in Postgres. Messages are only appended; the
// database rejects updates and deletes.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore returns a Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Create starts a conversation for athleteID and returns its id.
func (s *Store) Create(ctx context.Context, athleteID uuid.UUID) (uuid.UUID, error) {
	c, err := db.New(s.pool).CreateConversation(ctx, athleteID)
	if err != nil {
		return uuid.Nil, fmt.Errorf("create conversation: %w", err)
	}
	return c.ID, nil
}

// Load returns the messages of one of athleteID's conversations, oldest
// first. Another athlete's conversation is reported as not found.
func (s *Store) Load(ctx context.Context, athleteID, conversationID uuid.UUID) ([]Message, error) {
	q := db.New(s.pool)
	_, err := q.GetConversation(ctx, db.GetConversationParams{ID: conversationID, AthleteID: athleteID})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrConversationNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get conversation: %w", err)
	}
	rows, err := q.ListChatMessages(ctx, conversationID)
	if err != nil {
		return nil, fmt.Errorf("list messages: %w", err)
	}
	out := make([]Message, 0, len(rows))
	for _, r := range rows {
		var m Message
		if err := json.Unmarshal(r.Content, &m); err != nil {
			return nil, fmt.Errorf("decode message %d: %w", r.Seq, err)
		}
		if r.Model != nil {
			m.Call = &Call{Model: *r.Model}
			if r.InputTokens != nil {
				m.Call.InputTokens = int64(*r.InputTokens)
			}
			if r.OutputTokens != nil {
				m.Call.OutputTokens = int64(*r.OutputTokens)
			}
			if r.CostUsd != nil {
				m.Call.CostUSD = *r.CostUsd
			}
		}
		out = append(out, m)
	}
	return out, nil
}

// Append writes msgs after the first `after` messages of the conversation,
// all or none. If the conversation no longer has exactly `after` messages
// (another turn got there first), nothing is written and ErrConflict is
// returned: two turns answered from the same history must not interleave.
func (s *Store) Append(ctx context.Context, conversationID uuid.UUID, after int, msgs []Message) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q := db.New(tx)
		for i, m := range msgs {
			content, err := json.Marshal(m)
			if err != nil {
				return fmt.Errorf("encode message: %w", err)
			}
			p := db.AppendChatMessageParams{
				ConversationID: conversationID,
				Seq:            int32(after + i + 1), //nolint:gosec // conversations are bounded far below 2^31
				Role:           string(m.Role),
				Content:        content,
			}
			if c := m.Call; c != nil {
				in, out := int32(c.InputTokens), int32(c.OutputTokens) //nolint:gosec // per-call counts are far below 2^31
				p.Model, p.InputTokens, p.OutputTokens, p.CostUsd = &c.Model, &in, &out, &c.CostUSD
			}
			if err := q.AppendChatMessage(ctx, p); err != nil {
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && pgErr.Code == "23505" {
					return ErrConflict // unique_violation on (conversation_id, seq)
				}
				return fmt.Errorf("append message: %w", err)
			}
		}
		return nil
	})
}

// Usage is what an athlete has asked and spent in a period.
type Usage struct {
	Questions int
	CostUSD   float64
}

// UsageSince returns athleteID's usage across all conversations since t.
func (s *Store) UsageSince(ctx context.Context, athleteID uuid.UUID, t time.Time) (Usage, error) {
	r, err := db.New(s.pool).ChatUsageSince(ctx, db.ChatUsageSinceParams{AthleteID: athleteID, Since: t})
	if err != nil {
		return Usage{}, fmt.Errorf("chat usage: %w", err)
	}
	return Usage{Questions: int(r.Questions), CostUSD: r.CostUsd}, nil
}
