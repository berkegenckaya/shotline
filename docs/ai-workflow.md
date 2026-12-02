# How this project was built with AI

I was new to Go when I started shotline. I built it with an AI coding
assistant (Claude Code) as a pair: it wrote most of the code, and I set the
direction, made the product calls, and worked through every step until I
could explain it. This page describes how that worked, what I did to avoid
trusting output I had not checked, and where the AI was wrong.

The raw, as-it-happened record of mistakes is [ai-log.md](ai-log.md). This
page is the summary.

## In numbers

Up to the end of phase 4 (see the [plan](plan.md)):

| | |
|---|---|
| Commits | 42 |
| Co-written with the AI (`Co-Authored-By` trailer) | 40 |
| Written by me alone | 2 (`feat(units)`, `test(ingest)` validation tests) |
| AI mistakes logged while building | 13 |

Every commit that the AI helped write says so in its trailer. Nothing is
hidden in the history.

## Who decided what

**Decided by me**

- The domain (golf launch-monitor data) and the scope: an MVP cut-off after
  the event pipeline, with the rest in later phases.
- Deploying to my own cloud account with a budget alert (the next phase),
  not a throwaway sandbox.
- Using AI in the product as well as to build it (a session coaching
  summary, planned).
- The working style: small steps; every new Go concept explained to me
  before or while it is used; a short quiz after each step; some tests left
  for me to write.
- That the live page should be a real part of the demo, then that its first
  version was not good enough and needed a redesign.
- Paging the shot log on that page, which led to the cursor-anchored pages
  described below.

**Proposed by the AI, reviewed and accepted by me**

Most technical choices started as AI proposals that I questioned until I
understood the trade-off. Each is written up as an [ADR](adr/README.md);
the main ones:

- Transactional outbox instead of publishing to Pub/Sub from the request.
- Idempotency at both ends: `Idempotency-Key` on the API, event-id
  deduplication in consumers.
- Keyset (cursor) pagination instead of `OFFSET`.
- Signed, session-scoped watch tokens instead of putting device API keys
  in browsers.
- Resending a whole session when a live client reconnects, instead of
  resuming from `Last-Event-ID`. Late metrics from retried or replayed
  events would otherwise be missed.

## The loop for each step

1. **Plan the step** in a few lines: endpoints, tables, failure cases, and
   how the commits will be split.
2. **Implement in small commits.** Each commit is one logical change that
   builds on its own, with a Conventional Commit message whose body says
   *why*. Before a branch is shared, every commit on it is checked out
   and built and vetted on its own.
3. **Test against real infrastructure.** Integration tests run against a
   real Postgres in a container (testcontainers), and Pub/Sub tests run
   against the emulator. Everything runs with `-race`.
4. **Run it.** Before a step counts as done it is exercised end to end:
   `curl` against the running API, a fake launch monitor sending shots, and
   for the web page, a headless browser that checks the console and takes
   screenshots that get looked at.
5. **Explain it back.** The AI explains the new Go concepts and design
   decisions, in Turkish, with TypeScript comparisons. I answer a short
   quiz. Wrong answers are corrected before moving on.
6. **Log mistakes as they happen** in [ai-log.md](ai-log.md), never
   reconstructed afterwards.

The rules the AI works under are in [CLAUDE.md](../CLAUDE.md) at the root of
the repository: no framework or dependency without a stated reason, tests
for every exported behaviour, one logical change per commit, and never
rewriting pushed history.

## Checking the AI's work

Generated code that compiles and passes its own tests proves little. These
are the checks that caught real problems here:

| Check | Example from this repo |
|---|---|
| Compare against outside reference data | The ball-flight model is pinned against published average launch data. This is how an inverted spin axis was found: drivers "carried" 63 m with a 3 m apex. |
| Read generated code, not just the code you wrote | Reading sqlc's generated struct showed that an aggregate which can be NULL had become a plain `float64`, a crash waiting for the first club with a single shot. |
| Expected values you can compute by hand | The club stats test uses carries 100..140 and offsets -4..4, so the percentiles and the standard deviation (√10) can be checked on paper. |
| Mutation checks | Breaking the null handling on purpose (`if r.Shots > 1` to `if true`) to confirm the test fails, then restoring it. |
| Failure injection | A test kills the database connection of the live listener (`pg_terminate_backend`) and checks that delivery resumes. During the demo the API was killed mid-session to check that the page reconnects and no shot is lost. |
| Byte-level checks | A retried request had to return byte-identical bytes. This exposed `jsonb` reordering keys in stored responses. |
| Dependency checks | `go list -deps` confirmed that the API binary no longer pulls in the processor and the physics model after a refactor. |
| Looking at the screen | Screenshots caught a clipped chart label, a cramped header on phones, and a table whose rows wrapped. |

## Where the AI was wrong

The entries in [ai-log.md](ai-log.md) fall into a few patterns, and each
pattern is caught by a different kind of check:

- **Confident domain errors.** A sign error in the physics produced
  plausible-looking code with absurd output. *Caught by reference data.*
- **Assumptions about tools.** How sqlc types aggregates, that `jsonb`
  preserves key order, sqlc's config syntax for nullable types, whether SVG
  attributes resolve CSS variables. *Caught by reading generated output,
  linters, and running the code.*
- **Operational slips.** Restarting the API without a fixed token secret,
  which invalidated an open watch link, the exact failure the code warns
  about at startup. *Caught by watching the running system.*
- **Over-reach.** An optimistic time estimate, a helper that nothing used,
  importing a whole package for one constant. *Caught by self-review and
  dependency checks.*
- **Tests that pass for the wrong reason.** A test that a session with
  too few shots is skipped passed while the query returned no shots at
  all. *Caught by a neighbouring test; the skip test now asserts the
  count it relies on.* A green test only proves something if it fails
  when the code is wrong.
- **Wrong explanations.** While teaching, the AI once gave the wrong reason
  why a channel was buffered. *Caught because a quiz answer prompted a
  re-check.* Being taught by the tool means its explanations need checking
  too.

All of them were caught before anything was pushed, but most would have
passed a review that only read the diff.

## AI in the product

Closing a session produces coaching notes ([ADR 0014](adr/0014-ai-coaching-summary-runs-asynchronously.md)).
They follow the same principles as the rest of the system:

- **Asynchronous.** A consumer of `sessions.closed` writes them, so a slow
  or failing model never blocks a device.
- **Untrusted until validated.** Strict structured output holds the answer
  to a schema built for the session; our own validation then checks what a
  schema cannot. Invalid output is retried, then dead-lettered.
- **Versioned.** The prompt is a file with a version; the version and the
  exact model snapshot are stored with every summary.
- **Measured.** Tokens, cost and latency are stored and logged per call.
  Prices are configuration; without them a cost is "unknown", never a
  made-up zero.
- **Replaceable.** The model sits behind an interface. The first version
  used Claude; I then chose OpenAI, and the switch replaced one file and
  its tests.
- **Testable.** Tests run against a deterministic fake coach and a local
  stand-in for the API, so they check the request and the parsing without
  network or cost.

The coach chat is an agent: the model decides which of the athlete's data
to look at, through read-only tools, in a loop we host
([ADR 0015](adr/0015-coach-chat-agent-loop-hosted-in-the-service.md)).
On top of the principles above:

- **Authorization in code.** The athlete id is never something the model
  writes. Tools get it from the verified token; the worst a confused or
  manipulated model can do is name a session, and another athlete's
  session is "not found". A test asks every tool for a stranger's session.
- **Bounded.** Steps, cost and context are limited per answer and per
  conversation, and questions and spend per athlete per day. The last
  step is offered no tools, so a limit ends in an answer, not an error.
- **Tested without a model, then evaluated with one.** A scripted model
  drives the loop through tool calls, parallel calls, timeouts, failures
  and limits. A small opt-in eval runs fixed questions over fixed data
  against the real model and checks tool choice and quoted numbers.
