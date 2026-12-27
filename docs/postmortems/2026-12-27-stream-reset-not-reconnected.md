# Stream steps failed during a dev rollout: an HTTP/2 stream reset did not reconnect

## TL;DR

- **What happened:** On 2026-12-27 at 06:14Z, two flow runs on dev failed when a rollout closed their event streams.
- **Impact:** 2 test runs failed on dev. 0 customer errors were seen. Both runs deleted their test data.
- **Cause:** The API closed the streams after its 15 s drain. The runner did not know the HTTP/2 form of a cut stream.
- **Fix:** Three new runs passed at 06:16Z, after the rollout. echopoint-runner#193 adds the HTTP/2 form.
- **Still open:** A1: routine, 2026-12-27, ships echopoint-runner#193. A2: routine, 2026-12-27, ships ci-workflows#83. A3: routine, 2026-12-30, updates the runner in the CLI and in Cloud, and checks a real cut.

```mermaid
flowchart LR
  E0["Change: Stream steps learn to reconnect (runner v0.117.0)<br/><small>~18:08</small>"]
  E1["Trigger: The 15 s drain ends and the API closes the first stream<br/><small>06:14:43 · T+0s</small>"]
  E2["Detected: The routine reads both failed runs<br/><small>06:15:16 · T+33s</small>"]
  E3["Resolved: Three new runs pass after the rollout<br/><small>06:16:56 · T+2m 13s</small>"]
  E0 --> E1
  E1 --> E2
  E2 --> E3
  O0["OPEN: A1 Treat an HTTP/2 stream reset from the peer li... (Nanostack routine (echopoint-investigation))"]
  O1["OPEN: A2 Add the message to the gate's transport list... (Nanostack routine (echopoint-investigation))"]
  O2["OPEN: A3 Pin the new runner in the CLI and in Cloud, t... (Nanostack routine (echopoint-investigation))"]
  E3 -.-> O0
  E3 -.-> O1
  E3 -.-> O2
  class E1 problem
  class E3 root
  class O0,O1,O2 open
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

| | |
|---|---|
| **Date** | 2026-12-27 |
| **Severity** | SEV4 |
| **Status** | In review |
| **Service** | echopoint-runner |
| **Authors** | Nanostack routine (echopoint-investigation) |
| **Duration** | 2m 13s (trigger to resolution) |
| **Time to detect** | 33s |

> Blameless: this document names systems, processes and missing guards, not people.

## Summary

At 06:14Z on 2026-12-27 a dev rollout of Echopoint closed two event streams that flow runs were reading. Both stream steps failed with `SSE stream read error` and turned their runs red. The runner has reconnected cut streams since v0.117.0, but it knew only a TCP reset and an unexpected EOF. Cloudflare serves HTTP/2 and passed on the cut as a stream reset, which matched neither. echopoint-runner#193 treats that reset like a TCP reset, and ci-workflows#83 lets the deploy gate rerun such a flow.

## Impact

Two runs of a new, untagged test flow failed on dev. No deploy gate and no monitor was running that flow. A customer flow that reads a stream behind an HTTP/2 proxy fails the same way when the target restarts. Whether that has happened is not known: a customer run's error text was not searched.

- **2** failed test runs (dev)
- **0** customer errors seen
- **0** test resources left behind
- **0** stream reconnects in service logs in 14 days

## Trigger

The dev rollout of 5492fe06 reached the end of the 15 s HTTP drain while two streams were open.

## Detection

The routine started both runs itself and read the failure 22 s after the second cut. In a gate the same cut would have shown as a red flow, and the gate would not have rerun it.

## Resolution

The rollout ended, and the next three runs passed. The flow now waits 55 s before it opens its stream. echopoint-runner#193 is the permanent fix.

## Timeline (UTC)

| Time | | Event |
|---|---|---|
| ~18:08 | T−36d 12h | **Stream steps learn to reconnect (runner v0.117.0)** echopoint-runner#132 reconnects after a TCP reset or an unexpected EOF. ([link](https://github.com/nanostack-dev/echopoint-runner/pull/132)) |
| 06:14:28 | T−15s | **Dev rollout of 5492fe06 stops the first API replica** `nano: shutdown requested`, replica 2; replica 1 follows at 06:14:39Z. |
| 06:14:43 | T+0s | **The 15 s drain ends and the API closes the first stream** `http server drain timed out; connections closed`. The API logs the stream as 200 after 23 s. |
| 06:14:54 | T+11s | **The second replica closes the second stream** The runner prints `SSE stream read error: stream error: stream ID 7; INTERNAL_ERROR; received from peer`. |
| 06:15:16 | T+33s | **The routine reads both failed runs** |
| 06:16:56 | T+2m 13s | **Three new runs pass after the rollout** The flow now opens its stream only for the end of the run. |

## Root cause analysis: the five whys

Start at the impact and ask why until the answer is something the team can change. Solid edges ask why it happened; dashed edges ask why the impact was as large as it was.

```mermaid
flowchart TD
  P["Two flow runs failed although the API only restarted"]
  W1["The stream step ended with an error in place of a second connection"]
  W2["The retry rule did not recognise an HTTP/2 stream reset"]
  W3["Every test of the rule cut an HTTP/1.1 connection"]
  R1["R1 · The rule was proven only on a protocol that targets behind Cloudflare do not use"]
  W4["In a deploy gate the same cut would hold a change off prod"]
  W5["The gate recognises transport failures by their text"]
  R2["R2 · The text list holds only the forms seen before, so each new form can stop a deploy once"]
  P -->|why?| W1
  W1 -->|why?| W2
  W2 -->|why?| W3
  W3 -->|why?| R1
  P -.->|why so bad?| W4
  W4 -->|why?| W5
  W5 -->|why?| R2
  class P problem
  class R1,R2 root
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

- **Problem:** Two flow runs failed although the API only restarted
  - **Why?** The stream step ended with an error in place of a second connection _Evidence: `SSE stream read error: stream error: stream ID 7; INTERNAL_ERROR; received from peer` in both runs; no `SSE node reconnecting` line_
    - **Why?** The retry rule did not recognise an HTTP/2 stream reset _Evidence: `retryableTransportError` in `pkg/node/request_retry.go` matched `ECONNRESET`, `EOF` and `ErrUnexpectedEOF` only_
      - **Why?** Every test of the rule cut an HTTP/1.1 connection _Evidence: `scriptedSseServer` and `resettingServer` used `httptest.NewServer`, which serves HTTP/1.1_
        - **Why?** The rule was proven only on a protocol that targets behind Cloudflare do not use → **Root cause R1** (fixed by A1, A3)
  - **Why so bad?** In a deploy gate the same cut would hold a change off prod _Evidence: The gate's transport expression did not match the message; ci-workflows#83 adds it_
    - **Why?** The gate recognises transport failures by their text _Evidence: `transport=` in `.github/workflows/echopoint-test.yml`_
      - **Why?** The text list holds only the forms seen before, so each new form can stop a deploy once → **Root cause R2** (fixed by A2)

## Root causes

- **R1** The rule was proven only on a protocol that targets behind Cloudflare do not use
- **R2** The text list holds only the forms seen before, so each new form can stop a deploy once

## Contributing factors

- The API ends open streams 15 s after a stop signal, so a longer stream is always cut by a rollout.
- The test flow kept its stream open for the full 60 s of the run it watched.

## Lessons learned

### What went well

- The always steps of both runs deleted the flow and the organization.

### What went wrong

- The reconnect was considered finished without one test over HTTP/2.
- The parked item for it waited for a gate to show a reconnect, and none did for five weeks.

### Where we got lucky

- The rollout overlapped an untagged test flow, not a deploy gate.

## Action items

| ID | Action | Type | Owner | Due | Status | Ticket | Fixes |
|---|---|---|---|---|---|---|---|
| A1 | Treat an HTTP/2 stream reset from the peer like a TCP reset, with tests over HTTP/2 for stream and request steps | prevent | Nanostack routine (echopoint-investigation) | 2026-12-27 | in progress | [echopoint-runner#193](https://github.com/nanostack-dev/echopoint-runner/pull/193) | R1 |
| A2 | Add the message to the gate's transport list and its self-test, and to the suite script | mitigate | Nanostack routine (echopoint-investigation) | 2026-12-27 | in progress | [ci-workflows#83](https://github.com/nanostack-dev/ci-workflows/pull/83) | R2 |
| A3 | Pin the new runner in the CLI and in Cloud, then find a `SSE node reconnecting` line for a stream that a dev rollout cut | detect | Nanostack routine (echopoint-investigation) | 2026-12-30 | open |  | R1 |

## Responders

- **Triage and fix**: Nanostack routine (echopoint-investigation)

## Messaging

### Internal

Two test runs failed on dev at 06:14Z on 2026-12-27: a rollout cut their streams and the runner did not reconnect over HTTP/2. No customer impact seen. Fix: echopoint-runner#193.

### Customers

None: no customer impact was seen.

## Supporting information

- [Atelier postmortem](http://nanostack-dev-1340p:4320/postmortems/01a2b64b-7cf6-7df4-8675-d7734bb2e730)
- [echopoint-runner#193](https://github.com/nanostack-dev/echopoint-runner/pull/193)
- [ci-workflows#83](https://github.com/nanostack-dev/ci-workflows/pull/83)
