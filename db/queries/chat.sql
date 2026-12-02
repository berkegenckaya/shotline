-- name: CreateConversation :one
INSERT INTO chat_conversations (athlete_id) VALUES ($1)
RETURNING *;

-- name: GetConversation :one
-- Scoped to the athlete, like sessions: someone else's conversation looks
-- the same as a missing one.
SELECT * FROM chat_conversations WHERE id = $1 AND athlete_id = $2;

-- name: ListChatMessages :many
SELECT * FROM chat_messages
WHERE conversation_id = $1
ORDER BY seq;

-- name: AppendChatMessage :exec
INSERT INTO chat_messages (
    conversation_id, seq, role, content, model, input_tokens, output_tokens, cost_usd
) VALUES (
    @conversation_id, @seq, @role, @content, @model, @input_tokens, @output_tokens, @cost_usd
);

-- name: ChatUsageSince :one
-- What an athlete has asked and spent since a point in time, across all
-- their conversations: the daily limit is checked against this.
SELECT
    count(*) FILTER (WHERE m.role = 'user')::integer AS questions,
    coalesce(sum(m.cost_usd), 0)::float8              AS cost_usd
FROM chat_messages m
JOIN chat_conversations c ON c.id = m.conversation_id
WHERE c.athlete_id = @athlete_id AND m.created_at >= @since;
