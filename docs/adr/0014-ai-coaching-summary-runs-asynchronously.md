# 14. AI coaching summary runs asynchronously

- Status: Accepted
- Date: 2026-12-02

## Context

Closing a session should produce a short coaching summary from a language model. Model calls are slow, can fail, cost money, and return text that nobody has checked.

## Decision

- **Asynchronous.** A consumer of `sessions.closed` writes the summary; the close request never waits for a model. The summary reaches open watch pages through a Postgres NOTIFY, like processed shots.
- **Wait for complete data.** The close event can overtake the session's last shots, which travel on another topic. Until every shot has metrics the message is retried. Sessions under ten shots are marked `skipped` without a model call.
- **Model output is untrusted input.** The request uses strict structured output with a schema built per session, so club fields can only name clubs that were hit. `Summary.Validate` then checks what a schema cannot express (lengths, counts, duplicates, the clubs again) for every coach alike. Invalid output is retried; a refusal is reported as permanent.
- **No locks during the call.** The model is called outside any transaction; the summary and the consumer's dedupe row commit together.
- **Traceable and costed.** The prompt is a versioned file (`internal/coach/prompts/v1.md`); the prompt version, the exact model snapshot that answered, tokens, cost and latency are stored with each summary and logged per call.
- **Provider behind an interface.** `coach.Coach` has an OpenAI implementation and a deterministic fake used by tests and by anyone running the project without a key. The default model is `gpt-6-luna`, the cheapest in its family, which is enough to summarise one small table; `COACH_MODEL` overrides it. Prices are configuration (`COACH_PRICE_IN/OUT`), not code; without them a cost is logged as unknown rather than zero.

## Consequences

- A slow or failing model never blocks a device.
- Summaries can be compared across prompt versions and models.
- The provider was switched from Claude to OpenAI by replacing one file and its tests; nothing else changed.
- Known limitations:
  - ~~`Consume` nacks every error, so a permanent one (a refusal) is still retried until the dead-letter limit of five; each retry is a model call.~~ Since phase 7, `Consume` sends an error wrapping `pubsub.ErrPermanent` to the dead-letter topic at once, so a refusal costs one call.
  - If a shot is dead-lettered, its session's summary waits too, and is dead-lettered after five attempts; replaying both recovers it.
  - Two deliveries racing each other can both call the model; only the first commit is stored. The rare double cost is accepted to avoid holding locks during a call.
  - Numbers quoted in the model's text cannot be checked mechanically; the prompt forbids inventing them.

## Alternatives considered

- **Call the model in the close request.** Ties the device's request to the model's latency and failures.
- **Trust the schema alone.** A schema cannot express lengths or counts, and the fake coach would skip it entirely.
- **Hard-code model prices.** They change, and a wrong price is worse than an unknown one.
