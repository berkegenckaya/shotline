# 15. Coach chat: an agent loop hosted in the service

- Status: Accepted
- Date: 2026-12-02

## Context

Athletes should be able to ask questions about their own data ("why does my 7 iron go right?", "how does my driver compare with last week?"). The model has to decide which data to look at, so this is an agent: a loop of model calls and tool calls, not one request.

## Decision

- **Host the loop ourselves** in Go, on the provider's tool-calling API. The tools read our own Postgres; there is nothing to sandbox, and the loop is ordinary, testable service code.
- **Read-only tools over existing services:** list sessions, a session's coaching summary, per-club stats (optionally over a date range), compare two sessions, list a session's shots.
- **Authorization in code, not in the prompt.** The athlete id is never a tool argument; the server takes it from the token and passes it to every tool, so the model cannot ask for anyone else's data.
- **Bounded:** a maximum number of steps per answer, a token and cost ceiling per conversation, timeouts per call, and a daily limit per athlete. Independent tool calls run concurrently and return together.
- **Append-only history** in Postgres, so a conversation can be resumed and audited.
- **Streamed** over the existing SSE plumbing: text as it is written, tool steps as they run.
- **Its own token:** a short-lived, HMAC-signed chat token scoped to one athlete, issued with the device key, like watch tokens (ADR 0008) but athlete-wide.
- **Tested without a model:** a scripted fake model drives the loop through tool calls, limits and errors; a small eval set over fixed fixture data checks tool choice and quoted numbers against the real model, opt-in only.

## Implementation notes

- Limits as built: six model calls per answer (the sixth offered no
  tools), $0.05 per answer, 60k input tokens per conversation, 90 s per
  model call, 10 s per tool call; per athlete per UTC day 50 questions and
  $1, configurable.
- Tokens: the purpose is signed into every token, so watch and chat
  tokens can share one secret. The chat token reaches the page in the URL
  fragment and is then sent only as an `Authorization` header (fetch, not
  EventSource).
- A turn is stored even when the answer fails, so paid calls count towards
  the daily limit; a turn written from stale history fails with a conflict.

## Consequences

- The loop, its limits and its authorization are code that can be read and tested.
- We own retries, limits and context size; a hosted agent service would own some of that for us.

## Alternatives considered

- **A hosted agent service** that runs the loop and calls our tools. Less code to own, but it adds a beta dependency and per-session runtime cost, and the interesting part of the system would live elsewhere.
- **One request with all the athlete's data in the prompt.** Simple, but it grows with history and cannot follow up on what it finds.
