# Each runner release lost the flow runs in progress, because a stopping runner no longer renewed its leases

## TL;DR

- **What happened:** On 2026-12-26 and 2026-12-27, runner releases ended flow runs that were still in progress.
- **Impact:** 6 prod runs and 2 dev runs failed. All were in our own organizations. 0 customer runs failed.
- **Cause:** A runner that stopped sent no more heartbeats. Echopoint takes a run back after 30 seconds without a heartbeat.
- **Fix:** echopoint-runner#170 keeps the heartbeats until the last run has reported. Prod has it since 02:00Z on 2026-12-27.
- **Still open:** A3: choose how a release treats runs longer than 45 seconds. Owner: infra maintainers. Due date: 2027-01-10.

```mermaid
flowchart LR
  E0["Change: The first of nine runner releases starts<br/><small>23:13:54</small>"]
  E1["Trigger: The prod runner is told to stop while it holds a run<br/><small>23:28:29 · T+0s</small>"]
  E2["Detected: Log error fires in alerts-prod<br/><small>23:29:21 · T+52s</small>"]
  E3["Mitigated: The fixed runner is live on prod<br/><small>02:00:24 · T+2h 31m</small>"]
  E4["Resolved: Echopoint marks the last two lost runs as failed<br/><small>02:01:39 · T+2h 33m</small>"]
  E0 --> E1
  E1 --> E2
  E2 --> E3
  E3 --> E4
  O0["OPEN: A3 Choose how a release treats runs longer than... (Infra maintainers)"]
  E4 -.-> O0
  class E1 problem
  class E4 root
  class O0 open
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

| | |
|---|---|
| **Date** | 2026-12-26 |
| **Severity** | SEV3 |
| **Status** | In review |
| **Service** | echopoint-runner |
| **Authors** | Nanostack routine (grafana-watch) |
| **Duration** | 2h 33m (trigger to resolution) |
| **Time to detect** | 52s |
| **Time to mitigate** | 2h 31m |

> Blameless: this document names systems, processes and missing guards, not people.

## Summary

Between 23:28Z on 2026-12-26 and 01:59Z on 2026-12-27, runner releases ended 8 flow runs as failed: 6 in our prod organization and 2 in dev. A runner that is told to stop finishes its runs for up to 45 seconds. It stopped its heartbeats at once, so the 30 second lease ended first and Echopoint refused the results. The defect is as old as the runner, but 22 prod rollouts in the two weeks before met no long run. Then nine changes reached prod in two and a half hours while flows were running. echopoint-runner#170 keeps the heartbeats until the last run has reported. Runs that need more than 45 seconds after the stop are still lost, and that needs a decision.

## Impact

The lost runs belong to our own CI and dev organizations. Echopoint showed each one as failed with an expired lease about two minutes later, whatever its real result. Customers who run this version of the runner had the same defect at each restart; no such case is known.

- **6** prod runs lost
- **2** dev runs lost
- **9** prod rollouts from 23:28Z to 02:00Z
- **0** runs lost in the 3 rollouts per environment that stopped a fixed runner

## Trigger

The rollout of `main-7064781` stopped the prod runner at 23:28:29Z while it held a run.

## Detection

The prod `Log error` alert fired at 23:29:21Z. It names the refused report, not the release. Three of the six lost prod runs wrote no error line, because the runner process ended first. Another session found the cause by reading the code.

## Resolution

echopoint-runner#170 was merged at 01:44:47Z and reached prod at 02:00:24Z. The rollout that brought it to dev still stopped an old runner, which lost the last two runs.

## Timeline (UTC)

| Time | | Event |
|---|---|---|
| 23:13:54 | T−14m 35s | **The first of nine runner releases starts** ([link](https://github.com/nanostack-dev/echopoint-runner/actions/workflows/release.yml)) |
| 23:28:29 | T+0s | **The prod runner is told to stop while it holds a run** Its claim request is cancelled. No heartbeat follows. |
| 23:28:54 | T+25s | **The lease ends and Echopoint refuses the result** 409 `RUNNER_JOB_EVENT_REJECTED`, then 409 `RUNNER_JOB_COMPLETION_OUT_OF_SYNC`. |
| 23:29:21 | T+52s | **Log error fires in alerts-prod** |
| 00:26:46 | T+58m 17s | **The next release loses a second prod run** |
| 00:42:54 | T+1h 14m | **A third prod run is lost; it also outlived the 45 s** `shutdown grace period elapsed` at 00:43:14Z. |
| 01:00:45 | T+1h 32m | **One release loses two prod runs** |
| 01:44:16 | T+2h 15m | **The sixth and last prod run is lost** |
| 01:44:47 | T+2h 16m | **The fix is merged** ([link](https://github.com/nanostack-dev/echopoint-runner/pull/170)) |
| 01:59:32 | T+2h 31m | **The rollout of the fix to dev loses two dev runs** The runner that stopped was still the old version. |
| 02:00:24 | T+2h 31m | **The fixed runner is live on prod** `main-3a09b01` |
| 02:01:39 | T+2h 33m | **Echopoint marks the last two lost runs as failed** |
| 02:15:01 | T+2h 46m | **A stopped dev runner works 34 s more and loses nothing** The stop was at 02:14:27Z. This is longer than the 30 s lease. |

## Root cause analysis: the five whys

Start at the impact and ask why until the answer is something the team can change. Solid edges ask why it happened; dashed edges ask why the impact was as large as it was.

```mermaid
flowchart TD
  P["Flow runs were shown as failed because a new runner version was released"]
  W1["Echopoint refused the events and the result of a run that the runner was still working on"]
  W2["The lease of the run had ended: it lasts 30 seconds without a heartbeat"]
  W3["The runner sent no heartbeat after it was told to stop"]
  W4["The heartbeat loop used the same context as the claim loop, so the stop signal ended both"]
  R1["R1 · No test stopped a runner that held a run for longer than its lease"]
  W5["Four of the eight runs were still at work when the 45 seconds ended, so the fix alone would not have saved them"]
  W6["The stack ends a runner after 45 seconds, and 53 prod runs in 24 hours took longer; 15 took over 5 minutes"]
  R2["R2 · The runner is replaced stop-first with one replica, so a longer limit leaves the queue without a runner for that time"]
  W7["Eight runs were lost in one evening, after none in two weeks of rollouts"]
  W8["Nine changes reached prod in two and a half hours, each with its own rollout"]
  R3["R3 · Each merge to main releases and deploys the runner, and nothing waits for runs in progress"]
  P -->|why?| W1
  W1 -->|why?| W2
  W2 -->|why?| W3
  W3 -->|why?| W4
  W4 -->|why?| R1
  P -->|why?| W5
  W5 -->|why?| W6
  W6 -->|why?| R2
  P -.->|why so bad?| W7
  W7 -->|why?| W8
  W8 -->|why?| R3
  class P problem
  class R1,R2,R3 root
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

- **Problem:** Flow runs were shown as failed because a new runner version was released
  - **Why?** Echopoint refused the events and the result of a run that the runner was still working on _Evidence: Prod runner log, job `01a2b4ae-e0e4…`, 23:28:54Z: 409 `job is not currently claimed by this runner`_
    - **Why?** The lease of the run had ended: it lasts 30 seconds without a heartbeat _Evidence: `lease_expires_at` on the lines `marked expired runner claim as failed`_
      - **Why?** The runner sent no heartbeat after it was told to stop _Evidence: No heartbeat reached Echopoint from the stopped process; the leases ended at 23:28:54Z, 00:26:46Z, 00:42:54Z, 01:00:45Z and 01:44:16Z_
        - **Why?** The heartbeat loop used the same context as the claim loop, so the stop signal ended both _Evidence: The change to `Run` in [echopoint-runner#170](https://github.com/nanostack-dev/echopoint-runner/pull/170)_
          - **Why?** No test stopped a runner that held a run for longer than its lease _Evidence: `internal/runtime/shutdown_test.go` got this case in echopoint-runner#170_ → **Root cause R1** (fixed by A1)
  - **Why?** Four of the eight runs were still at work when the 45 seconds ended, so the fix alone would not have saved them _Evidence: `shutdown grace period elapsed` at 00:43:14Z, 01:01:05Z, 01:44:32Z and 01:59:51Z_
    - **Why?** The stack ends a runner after 45 seconds, and 53 prod runs in 24 hours took longer; 15 took over 5 minutes _Evidence: `duration_ms` of the completed runs on `echopoint-runner-prod`_
      - **Why?** The runner is replaced stop-first with one replica, so a longer limit leaves the queue without a runner for that time _Evidence: `stacks/echopoint-runner.prod.yml`: `replicas: 1`, `order: stop-first`, `ECHOPOINT_SHUTDOWN_GRACE_PERIOD=45s`_ → **Root cause R2** (fixed by A3)
  - **Why so bad?** Eight runs were lost in one evening, after none in two weeks of rollouts _Evidence: 22 prod runner stops from 2026-12-12 to 2026-12-26 21:00Z, with 0 lost prod runs_
    - **Why?** Nine changes reached prod in two and a half hours, each with its own rollout _Evidence: Service versions in the runner logs, 23:28Z to 02:00Z_
      - **Why?** Each merge to main releases and deploys the runner, and nothing waits for runs in progress _Evidence: `.github/workflows/release.yml` and the runner's `AGENTS.md`_ → **Root cause R3** (fixed by A2, A3)

## Root causes

- **R1** No test stopped a runner that held a run for longer than its lease
- **R2** The runner is replaced stop-first with one replica, so a longer limit leaves the queue without a runner for that time
- **R3** Each merge to main releases and deploys the runner, and nothing waits for runs in progress

## Contributing factors

- Browser flows made prod runner traffic many times larger that day, so a stop met a run far more often.
- The alert text names a 409 and not a release, so it does not point at the rollout.

## Lessons learned

### What went well

- The runner logs `shutdown grace period elapsed`, so the runs that no fix of the heartbeats can save are easy to count.

### What went wrong

- The stack file promised that runs in progress finish within the limit. Nobody had tested that with a real lease.

### Where we got lucky

- Only our own organizations had long runs on a runner that stopped.
- The defect was found before a self-hosted deploy runner, which allows 10 minutes, depended on it.

## Action items

| ID | Action | Type | Owner | Due | Status | Ticket | Fixes |
|---|---|---|---|---|---|---|---|
| A1 | Keep the heartbeats until the last run has reported, with a test that stops a runner during a run | prevent | Runner maintainers | 2026-12-27 | done | [echopoint-runner#170](https://github.com/nanostack-dev/echopoint-runner/pull/170) | R1 |
| A2 | Say in the runner guide that a rollout ends runs longer than the limit, and to group merges | process | grafana-watch routine | 2026-12-27 | done | [echopoint-runner#188](https://github.com/nanostack-dev/echopoint-runner/pull/188) | R3 |
| A3 | Choose how a release treats runs longer than 45 seconds: a longer limit, a second replica, or a release that waits for an idle runner | prevent | Infra maintainers | 2027-01-10 | open |  | R2, R3 |

## Responders

- **Investigator**: Nanostack routine (grafana-watch)

## Messaging

### Internal

Runner releases ended 8 of our own flow runs on the evening of 2026-12-26. The fix is live. Runs longer than 45 seconds are still lost when a release meets them.

### Customers

None needed.

## Supporting information

- [echopoint-runner#170](https://github.com/nanostack-dev/echopoint-runner/pull/170)
- [Atelier](http://nanostack-dev-1340p:4320/postmortems/01a2b578-2982-7a30-8cba-c4db1ee8ceef)
