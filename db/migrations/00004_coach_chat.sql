-- +goose Up
-- Coach chat history. Messages are only ever appended: a conversation can
-- be resumed by replaying it, and audited later exactly as the model saw it.

CREATE TABLE chat_conversations (
    id          uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    athlete_id  uuid NOT NULL REFERENCES athletes (id),
    created_at  timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX chat_conversations_athlete_idx ON chat_conversations (athlete_id, created_at DESC);

-- One row per message in the conversation: the athlete's question, each
-- model reply (text and/or tool calls) and each tool result. content holds
-- the message as the chat package encodes it, independent of the provider.
-- seq is assigned by the writer; the primary key turns two writers racing
-- on one conversation into a conflict instead of interleaved turns.
CREATE TABLE chat_messages (
    conversation_id  uuid NOT NULL REFERENCES chat_conversations (id),
    seq              integer NOT NULL CHECK (seq > 0),
    role             text NOT NULL CHECK (role IN ('user', 'assistant', 'tool')),
    content          jsonb NOT NULL,
    -- set on assistant messages: what the model call that wrote it cost
    model            text,
    input_tokens     integer,
    output_tokens    integer,
    cost_usd         double precision,
    created_at       timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (conversation_id, seq)
);

-- Append-only is enforced by the database, not only by the code that
-- happens to write today.
-- +goose StatementBegin
CREATE FUNCTION chat_messages_append_only() RETURNS trigger AS $$
BEGIN
    RAISE EXCEPTION 'chat_messages is append-only';
END;
$$ LANGUAGE plpgsql;
-- +goose StatementEnd

CREATE TRIGGER chat_messages_append_only
    BEFORE UPDATE OR DELETE ON chat_messages
    FOR EACH ROW EXECUTE FUNCTION chat_messages_append_only();

-- +goose Down
DROP TRIGGER chat_messages_append_only ON chat_messages;
DROP FUNCTION chat_messages_append_only();
DROP TABLE chat_messages;
DROP TABLE chat_conversations;
