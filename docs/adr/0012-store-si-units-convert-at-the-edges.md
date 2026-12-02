# 12. Store SI units, convert at the edges

- Status: Accepted
- Date: 2026-12-02

## Context

Devices report speeds in mph; golfers read yards; the physics model works in metres and seconds.

## Decision

Store every physical quantity in SI units (m/s, m, degrees, rpm). The API converts device input at ingest. Display units are a presentation concern; the watch page offers yards or metres.

## Consequences

- The physics model and the stats queries need no unit handling.
- One conversion point per direction, each tested (`internal/units`).

## Alternatives considered

- **Store what the device sends.** Every reader would have to know which unit each row uses.
