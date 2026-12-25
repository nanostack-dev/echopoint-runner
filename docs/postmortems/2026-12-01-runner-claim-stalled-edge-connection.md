# Runner job claims stalled 45 s on a silent edge connection: the control-plane client has no liveness check

## TL;DR

- **What happened:** On 2026-12-01 and 2026-12-02, idle runner claims on prod and dev failed after 45 s. Six claims failed this way in 14 days.
- **Impact:** 0 customer errors. 0 jobs delayed or failed. Each stall left one runner with no live claim for about 48 s.
- **Cause:** Packets stopped on the path from the runner host to the Cloudflare edge. The runner client has no HTTP/2 PING check, so a silent connection holds each request for 45 s.
- **Fix:** The runner retried after 3 s and the next claim answered 204. A REVIEW draft adds a PING check that fails a silent connection after about 15 s.
- **Still open:** A1: reviewer decides echopoint-runner#139 by 2026-12-18 (re-dated after three dev stalls on 2026-12-16). A3: infra owner records TCP retransmits on the runner hosts, due 2026-12-16, and compares them with the 2026-12-16 stalls.

```mermaid
flowchart LR
  E0["Trigger: Prod runner sends claim long poll<br/><small>19:21:52 · T+0s</small>"]
  E1["Detected: Prod claim fails at 45 s; runner logs a warn<br/><small>19:22:37 · T+45s</small>"]
  E2["Mitigated: Prod runner retries; next claim answers 204<br/><small>19:22:40 · T+48s</small>"]
  E3["Resolved: Dev retry answers 204; no stall since<br/><small>00:12:17 · T+4h 50m</small>"]
  E0 --> E1
  E1 --> E2
  E2 --> E3
  O0["OPEN: A1 Bound a silent control-plane connection: HTTP... (echopoint-runner reviewer)"]
  O1["OPEN: A3 Find where packets stop: record TCP retransmi... (infra owner)"]
  E3 -.-> O0
  E3 -.-> O1
  class E0 problem
  class E3 root
  class O0,O1 open
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

| | |
|---|---|
| **Date** | 2026-12-01 |
| **Severity** | SEV3 |
| **Status** | Draft |
| **Service** | echopoint-runner |
| **Authors** | Nanostack routine (grafana-watch) |
| **Duration** | 4h 50m (trigger to resolution) |
| **Time to detect** | 45s |
| **Time to mitigate** | 48s |

> Blameless: this document names systems, processes and missing guards, not people.

## Summary

Six times in 14 days (prod 4, dev 2), an idle self-hosted runner's `POST /runner/jobs/next` long poll reached Traefik 31 to 32 s late, or never, and failed on the runner's 45 s request timeout. The stall sat on the runner host to Cloudflare edge path: cloudflared logged only the final cancel, and the dev origin is loopback. The runner sends every control-plane request on one HTTP/2 connection with no PING check, so a silent connection holds each request until the 45 s timeout. Each time the runner was idle, retried 3 s later and got a 204, so no job waited or failed. The same stall during a run would hold heartbeats past the 30 s lease and lose the result. A draft REVIEW PR adds an HTTP/2 PING check (fail after 15 s of silence) plus dial and TLS bounds; the cause of the packet stall itself is still open.

## Impact

No customer impact. No job was queued, launched or failed during the two stalls of this window, and the four earlier ones hit idle runners too. Each stall left one runner with no live claim for about 48 s and logged two warn lines.

- **6** claim stalls in 14 days (prod 4, dev 2)
- **45 s** per stall before the runner gave up
- **0** jobs delayed or failed

## Trigger

At 2026-12-01T19:21:52Z the prod runner on 8845hs sent a claim long poll to `api.echopoint.dev`; Traefik received it at 19:22:23.98Z, 31.4 s later, and the runner's 45 s timeout cut it at 19:22:37Z.

## Detection

Late. The runner logs each stall at warn, and the 2026-11-15 grafana-watch notes called single claim timeouts normal background, so no ledger row counted them. The 2026-12-02T03:01Z run found a second stall in 5 h, queried 14 days, found six, and opened this postmortem.

## Resolution

Each stall ended by itself: the runner retried after its 3 s backoff on the same connection and the next claim answered 204 in 20 s. The permanent guard is the REVIEW draft in echopoint-runner: an HTTP/2 PING after 10 s of silence and a 5 s answer bound close a dead connection after about 15 s, so the retry opens a new connection.

## Timeline (UTC)

| Time | | Event |
|---|---|---|
| ~02:36 | T−16d 16h | **Edge blip: 9 claim timeouts, run notes call it background** grafana-watch run notes: single claim timeouts (~1–7/day) are normal background. No ledger row. |
| ~02:25 | T−13d 16h | **Prod claim stall: request never reaches the API** Runner `Client.Timeout exceeded while awaiting headers` at 02:26:20Z; no API row for the request. |
| ~02:34 | T−11d 16h | **Prod claim stall: API sees it after the client left** |
| ~07:12 | T−11d 12h | **Dev claim stall: API sees it after the client left** |
| ~05:27 | T−10d 13h | **Prod claim stall: request never reaches the API** |
| 19:21:52 | T+0s | **Prod runner sends claim long poll** Runner log `waiting for runner job via long poll` 19:21:52.53Z; Traefik span (trace `78e825a2…`) starts 19:22:23.98Z. |
| 19:22:37 | T+45s | **Prod claim fails at 45 s; runner logs a warn** `runner control-plane request failed` duration 45000 ms; API logs 499 `Request abandoned by client`; cloudflared logs only `Incoming request ended abruptly`. |
| 19:22:40 | T+48s | **Prod runner retries; next claim answers 204** Retry after the 3 s backoff; `claim_next` 204 in 20.07 s at 19:23:00Z. |
| 21:01:00 | T+1h 39m | **grafana-watch run records the stall as a note** |
| 00:11:09 | T+4h 49m | **Dev runner claim stalls the same way** Sent 00:11:09.40Z, Traefik span (trace `61b96c3f…`) starts 00:11:41.85Z (32.4 s), timeout 00:11:54.41Z; cloudflared on 1340p forwards to loopback `127.0.0.1:80`. |
| 00:12:17 | T+4h 50m | **Dev retry answers 204; no stall since** |
| 03:01:00 | T+7h 39m | **grafana-watch counts 6 stalls in 14 days** VictoriaLogs: `failed to claim runner job` with `Client.Timeout` 2026-11-17 → 2026-12-02. |
| ~03:40 | T+8h 18m | **REVIEW draft echopoint-runner#139: HTTP/2 PING liveness** ([link](https://github.com/nanostack-dev/echopoint-runner/pull/139)) |
| ~13:31 | T+14d 18h | **Dev claim stall: request never reaches the API** swarm-dev-1 on 1340p, `Client.Timeout exceeded while awaiting headers` at 13:32:28Z; no API row, no cloudflared row. |
| ~13:40 | T+14d 18h | **Dev claim stall: Traefik sees it 31 s late** Traefik span starts 13:41:15.16Z; timeout 13:41:29.05Z; API 499, cloudflared `Incoming request ended abruptly` connIndex 3. |
| ~13:48 | T+14d 18h | **Dev claim stall: Traefik sees it 30 s late** Traefik span (trace `aec81216…`) starts 13:49:07.10Z; timeout 13:49:22.60Z; 0 dev jobs queued (no queued-age series). |
| 15:01:00 | T+14d 19h | **grafana-watch counts the repeat; A1 re-dated 2026-12-18** First stalls since 2026-12-02; A1 (review echopoint-runner#139) was past its 2026-12-09 date. |

## Root cause analysis: the five whys

Start at the impact and ask why until the answer is something the team can change. Solid edges ask why it happened; dashed edges ask why the impact was as large as it was.

```mermaid
flowchart TD
  P["An idle runner's job claim failed after 45 s, six times in 14 days, leaving the runner about 48 s with no live claim"]
  W1["The claim reached Traefik 31 to 32 s after the runner sent it, or never reached the API"]
  W2["The delay sat on the runner host to Cloudflare edge path, upstream of cloudflared"]
  W3["Packets on that path stopped for tens of seconds; whether the LAN or Cloudflare dropped them is not known"]
  W4["The runner sends every control-plane request on one HTTP/2 connection and never checks that it still carries packets"]
  W5["A silent connection holds each request until the 45 s request timeout"]
  R1["R1 · The control-plane client sets no liveness bound (HTTP/2 PING, dial and TLS timeouts) below its request timeout"]
  W6["Six repeats over 14 days stayed notes, so nobody looked for a cause"]
  W7["A run note called single claim timeouts normal background, and the 14-day repeat rule counts only ledger rows"]
  R2["R2 · The watch let a run note classify a recurring warn as background without a ledger row to count its repeats"]
  W8["The same stall during a run would lose the job result, not only a claim"]
  W9["A heartbeat on a silent connection waits 45 s, longer than the 30 s lease, so the control plane expires the job"]
  W10["The request timeout was set for slow answers, not for a dead connection, and nothing tied it to the lease TTL"]
  R3["R3 · No bound on a silent connection sits below the lease TTL for heartbeats and completion"]
  P -->|why?| W1
  W1 -->|why?| W2
  W2 -->|why?| W3
  W1 -->|why?| W4
  W4 -->|why?| W5
  W5 -->|why?| R1
  P -.->|why so bad?| W6
  W6 -->|why?| W7
  W7 -->|why?| R2
  P -.->|why so bad?| W8
  W8 -->|why?| W9
  W9 -->|why?| W10
  W10 -->|why?| R3
  class P problem
  class R1,R2,R3 root
  class W3 open
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

- **Problem:** An idle runner's job claim failed after 45 s, six times in 14 days, leaving the runner about 48 s with no live claim
  - **Why?** The claim reached Traefik 31 to 32 s after the runner sent it, or never reached the API _Evidence: Traefik spans start 31.4 s (prod) and 32.4 s (dev) after the runner's send; 11-18 and 11-21 have no API row at all_
    - **Why?** The delay sat on the runner host to Cloudflare edge path, upstream of cloudflared _Evidence: cloudflared (8845hs prod, 1340p dev) logged nothing until the cancel; the dev origin is loopback `127.0.0.1:80`, which cannot stall a dial_
      - **Why?** Packets on that path stopped for tens of seconds; whether the LAN or Cloudflare dropped them is not known → _open, still investigating_
    - **Why?** The runner sends every control-plane request on one HTTP/2 connection and never checks that it still carries packets _Evidence: `newClient` in `internal/controlplane/client.go` sets only `http.Client.Timeout`; the default transport sends no HTTP/2 PING_
      - **Why?** A silent connection holds each request until the 45 s request timeout _Evidence: Test `TestClaimFailsFastOnAStalledConnection` waits the full 30 s timeout without the PING config_
        - **Why?** The control-plane client sets no liveness bound (HTTP/2 PING, dial and TLS timeouts) below its request timeout → **Root cause R1** (fixed by A1, A3)
  - **Why so bad?** Six repeats over 14 days stayed notes, so nobody looked for a cause _Evidence: grafana-watch run notes 2026-11-15 and 2026-12-01T21:01Z; no ledger row before 2026-12-02_
    - **Why?** A run note called single claim timeouts normal background, and the 14-day repeat rule counts only ledger rows _Evidence: `grafana-watch.md` run notes; `postmortem-loop.md` §1 repeat rule_
      - **Why?** The watch let a run note classify a recurring warn as background without a ledger row to count its repeats → **Root cause R2** (fixed by A2)
  - **Why so bad?** The same stall during a run would lose the job result, not only a claim _Evidence: `docs/technical/architecture.md`: lease TTL 30 s; heartbeats share the HTTP/2 connection and the 45 s request timeout_
    - **Why?** A heartbeat on a silent connection waits 45 s, longer than the 30 s lease, so the control plane expires the job
      - **Why?** The request timeout was set for slow answers, not for a dead connection, and nothing tied it to the lease TTL
        - **Why?** No bound on a silent connection sits below the lease TTL for heartbeats and completion → **Root cause R3** (fixed by A1)

## Root causes

- **R1** The control-plane client sets no liveness bound (HTTP/2 PING, dial and TLS timeouts) below its request timeout
- **R2** The watch let a run note classify a recurring warn as background without a ledger row to count its repeats
- **R3** No bound on a silent connection sits below the lease TTL for heartbeats and completion

## Contributing factors

- The runner logs a claim timeout at warn and retries, which is right for one stall but hid the repeat.
- cloudflared ships no logs to VictoriaLogs, so the edge hop needs SSH to read.

## Lessons learned

### What went well

- Traefik spans in VictoriaTraces gave the exact arrival time and split the delay from the long poll.
- The runner retry turned each stall into a 48 s gap with no lost job.

### What went wrong

- A run note overrode the repeat rule: six stalls went uncounted for 14 days.
- Traces older than about 10 days were gone, so the 11-18 and 11-21 stalls could not be timed.

### Where we got lucky

- All six stalls hit idle runners. A stall during a run would hold heartbeats past the 30 s lease and lose the result.
- No prod monitor burst was queued during a stall.

## Action items

| ID | Action | Type | Owner | Due | Status | Ticket | Fixes |
|---|---|---|---|---|---|---|---|
| A1 | Bound a silent control-plane connection: HTTP/2 PING after 10 s, 5 s answer, 10 s dial and TLS timeouts; regression test with a frozen proxy (re-dated from 2026-12-09 after the 2026-12-16 repeat; same decision date as the tunnel postmortem row 136 A6) | prevent | echopoint-runner reviewer | 2026-12-18 | open | [echopoint-runner#139](https://github.com/nanostack-dev/echopoint-runner/pull/139) | R1, R3 |
| A2 | Count every runner claim `Client.Timeout` on one ledger row and drop the 'normal background' note | process | Nanostack routine (grafana-watch) | 2026-12-02 | done |  | R2 |
| A3 | Find where packets stop: record TCP retransmits on 8845hs and 1340p and compare them with the next stall. Three dev stalls on 2026-12-16 13:32–13:49Z are the next stalls to compare | detect | infra owner | 2026-12-16 | open |  | R1 |

## Responders

- **Investigation**: Nanostack routine (grafana-watch)

## Messaging

### Internal

Runner claim long polls stalled 45 s six times in 14 days on the runner to Cloudflare path. No job affected. A REVIEW draft adds HTTP/2 PING liveness to the runner's control-plane client.

### Customers

None: no customer impact.

## Supporting information

- [Atelier postmortem](http://nanostack-dev-1340p:4320/postmortems/01a234c1-f90d-7b03-b5b2-0ef03605ba24)
- [Runner client (newClient)](https://github.com/nanostack-dev/echopoint-runner/blob/main/internal/controlplane/client.go)
- [Runner lease and retry contract](https://github.com/nanostack-dev/echopoint-runner/blob/main/docs/technical/architecture.md)
- [REVIEW draft echopoint-runner#139](https://github.com/nanostack-dev/echopoint-runner/pull/139)
