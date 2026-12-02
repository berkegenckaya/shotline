# 14. AI coaching summary runs asynchronously

- Status: Proposed
- Date: 2026-12-02

## Context

Closing a session should produce a short coaching summary from a language model. Model calls are slow, can fail, and cost money.

## Decision

Generate the summary in a consumer of the `sessions.closed` event, not in the request. Ask for structured output and validate it against a schema before storing. Store the prompt version and model with each summary, and log tokens, cost and latency per call. Tests use a deterministic fake model behind an interface.

## Consequences

- A slow or failing model never blocks a device.
- Invalid output is retried, then dead-lettered like any other poison message (ADR 0005).
- Summaries can be compared across prompt versions.

## Alternatives considered

- **Call the model in the close request.** Ties the device's request to the model's latency and failures.
