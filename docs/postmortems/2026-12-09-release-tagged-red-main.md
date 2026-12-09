# Runner v0.124.0 released from a lint-red main: Go 1.27.5 bumps merged over failing checks in runner, CLI and infra

## TL;DR

- **What happened:** On 2026-12-09, the runner Release workflow published v0.124.0 from a main commit whose lint failed. The CLI and infra main runs also went red.
- **Impact:** 0 customer errors. The v0.124.0 tag had no image for 11 min. No consumer pinned it. Runner and CLI main were red 14 min, infra image builds 27 min.
- **Cause:** An agent session merged echopoint-runner#142, echopoint-cli#120 and infra#410 while checks failed or still ran. Release tags every runner main push without waiting for tests, and these repos require no check.
- **Fix:** echopoint-runner#143 and echopoint-cli#121 removed the `embedlit` findings at 05:03Z. v0.125.0 replaced v0.124.0 at 05:04Z.
- **Still open:** A1 gate releases on green CI: runner REVIEW draft echopoint-runner#145, CLI open, due 2026-12-12. A2 require checks on runner, CLI and infra main, repository admins, 2026-12-12. A4 red-main alert drafted in echopoint-runner#145; human adds the webhook secret, 2026-12-16.

```mermaid
flowchart LR
  E0["Change: Go 1.27.5 bump commits pushed to runner#142 and cli#120<br/><small>04:48:06</small>"]
  E1["Trigger: runner#142 merges 14 s after its lint failed<br/><small>04:51:02 · T+0s</small>"]
  E2["Detected: Merging session pushes the embedlit fix (runner#143)<br/><small>04:57:50 · T+6m 48s</small>"]
  E3["Mitigated: cli#121 removes the embedlit findings<br/><small>05:02:55 · T+11m 53s</small>"]
  E4["Resolved: v0.125.0 replaces v0.124.0; runner main green<br/><small>05:04:11 · T+13m 09s</small>"]
  E0 --> E1
  E1 --> E2
  E2 --> E3
  E3 --> E4
  O0["OPEN: A1 Run Release only after Go Build and Test succ... (echopoint-investigation routine (runner draft); echopoint-cli maintainers (CLI, action-tag question))"]
  O1["OPEN: A2 Add rulesets on echopoint-runner, echopoint-c... (repository admins)"]
  O2["OPEN: A4 Post a failed runner main CI run to Mattermos... (echopoint-investigation routine (draft); repository admins (secret))"]
  E4 -.-> O0
  E4 -.-> O1
  E4 -.-> O2
  class E1 problem
  class E4 root
  class O0,O1,O2 open
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

| | |
|---|---|
| **Date** | 2026-12-09 |
| **Severity** | SEV4 |
| **Status** | In review |
| **Service** | echopoint-runner |
| **Authors** | Nanostack routine (echopoint-investigation) |
| **Duration** | 13m 09s (trigger to resolution) |
| **Time to detect** | 6m 48s |
| **Time to mitigate** | 11m 53s |

> Blameless: this document names systems, processes and missing guards, not people.

## Summary

On 2026-12-09 an agent session merged the Go 1.27.5 bumps echopoint-runner#142, echopoint-cli#120 and infra#410 while their checks failed or still ran. The new `modernize` linter flagged `embedlit` in test files, so both main CI runs went red; infra#410's patched image builds (traefik, gluetun, cloudflared) failed on main until infra#411 at 05:18Z, and no image was pushed from them. The runner Release workflow tags every push to main without waiting for tests, so it published v0.124.0 from the red commit; no image was built for it. echopoint-runner#143 and echopoint-cli#121 fixed the lint 12 minutes later and v0.125.0 replaced the tag. No consumer pinned v0.124.0 and no service ran it, so nothing reached a customer. This is a regression of the 2026-11-19 rejected-lease postmortem, whose action to gate releases on tests was past due.

## Impact

No customer impact. A released runner tag existed for 11 minutes with no container image, and a consumer that pinned it would have built against code whose lint failed. Main CI of echopoint-runner and echopoint-cli was red for about 14 minutes. Nothing deployed from the red commits. Infra's patched security images (traefik, gluetun, cloudflared) failed to build on main from 04:51Z to 05:19Z; the previous images stayed in use.

- **0** customer errors
- **11 min** v0.124.0 latest with no image
- **3** repos with a red main
- **14 s** runner#142 merged after its lint failed

## Trigger

echopoint-runner#142 (Go 1.27.5) merged at 04:51:02Z, 14 s after its `Lint echopoint-runner` check failed on 12 `embedlit` findings from the `modernize` linter that Go 1.27.5's golangci-lint enables.

## Detection

The merging session saw the red lint and pushed fixes from 04:57:50Z, 7 min after the merge. Nobody noticed that Release had tagged v0.124.0 from the red commit until the echopoint-investigation routine read the runner tags and main CI at 06:2xZ. No alert fires on a red runner or CLI main (action A4 of the 2026-11-19 postmortem, open past its due date).

## Resolution

The same agent session opened echopoint-runner#143 and echopoint-cli#121 (modernize embedlit) and merged them at 05:03Z and 05:02Z. Runner main went green on 309088c, Release tagged v0.125.0 at 05:04:11Z and the Deploy Router shipped it to the dev and prod runner services at 05:06Z.

## Timeline (UTC)

| Time | | Event |
|---|---|---|
| 04:48:06 | T−2m 56s | **Go 1.27.5 bump commits pushed to runner#142 and cli#120** ([link](https://github.com/nanostack-dev/echopoint-runner/pull/142)) |
| 04:50:48 | T−14s | **runner#142 lint fails; cli#120 merges with Verify running** runner#142 `Lint echopoint-runner` failed on `embedlit`. cli#120 merged before its Verify check finished. ([link](https://github.com/nanostack-dev/echopoint-cli/pull/120)) |
| 04:51:02 | T+0s | **runner#142 merges 14 s after its lint failed** ([link](https://github.com/nanostack-dev/echopoint-runner/pull/142)) |
| 04:51:30 | T+28s | **infra#410 merges; traefik build fails 9 s later** gluetun and cloudflared builds also failed. infra#411 (pin golang.org/x/net) fixed them at 05:18:59Z. ([link](https://github.com/nanostack-dev/infra/pull/410)) |
| 04:51:45 | T+43s | **CLI main lint fails on 0ea2044 (embedlit)** `internal/commands/flow_run_assertions_test.go:16:3: embedlit`. The CLI Release created no tag (chore commit). |
| 04:51:57 | T+55s | **Runner main lint fails on 4ba637b** 12 `embedlit` findings in test files. Test, image build and deploy were skipped. ([link](https://github.com/nanostack-dev/echopoint-runner/actions/runs/48231563799)) |
| 04:53:02 | T+2m 00s | **Release publishes v0.124.0 from the red 4ba637b** ([link](https://github.com/nanostack-dev/echopoint-runner/releases/tag/v0.124.0)) |
| 04:57:50 | T+6m 48s | **Merging session pushes the embedlit fix (runner#143)** The session that merged the bumps saw the red lint and opened the fix PRs. ([link](https://github.com/nanostack-dev/echopoint-runner/pull/143)) |
| 05:02:55 | T+11m 53s | **cli#121 removes the embedlit findings** ([link](https://github.com/nanostack-dev/echopoint-cli/pull/121)) |
| 05:03:25 | T+12m 23s | **runner#143 merges, before its own lint finished** ([link](https://github.com/nanostack-dev/echopoint-runner/pull/143)) |
| 05:04:11 | T+13m 09s | **v0.125.0 replaces v0.124.0; runner main green** ([link](https://github.com/nanostack-dev/echopoint-runner/releases/tag/v0.125.0)) |
| 05:06:53 | T+15m 51s | **Deploy Router ships 309088c to dev and prod runners** ([link](https://github.com/nanostack-dev/infra/actions/runs/48233522035)) |
| ~06:20 | T+1h 28m | **Routine finds the red runs and the red-commit tag** Found while reading main CI of every watched repo; no alert fired. |

## Root cause analysis: the five whys

Start at the impact and ask why until the answer is something the team can change. Solid edges ask why it happened; dashed edges ask why the impact was as large as it was.

```mermaid
flowchart TD
  P["Runner v0.124.0 was released from a main commit whose lint failed, and two repos ran a red main"]
  W1["runner#142, cli#120 and infra#410 merged while their checks had failed or were still running"]
  W2["The merging session did not wait for checks, and GitHub let the merge through"]
  W3["echopoint-runner, echopoint-cli and infra have no ruleset or branch protection that requires a check on main"]
  R2["R2 · Required checks exist only on three repos; runner, CLI and infra, which release or build on every main push, have none"]
  W4["The merge rule tells agents to use `gh pr merge --auto`, which merges at once in a repo with no required check"]
  R3["R3 · The agent merge procedure relies on a required check that some repos do not define, and says nothing for those repos"]
  W5["The Release workflow tagged v0.124.0 although main CI failed"]
  W6["Releases and CI are two independent push workflows; only the image build waits for lint and tests"]
  W7["The 2026-11-19 postmortem added a guide line instead of a guard, and its action A2 stayed open past 2026-12-03"]
  R1["R1 · A runner or CLI release tag does not depend on a green main CI, and its fix was left to a human with no follow-up"]
  W8["The red main ran 75 min unnoticed and was found only by a routine read"]
  W9["No alert fires on a failed runner or CLI main CI run"]
  R4["R4 · Main CI failures in release-on-push repos have no detection outside the routine's six-hourly read"]
  P -->|why?| W1
  W1 -->|why?| W2
  W2 -->|why?| W3
  W3 -->|why?| R2
  W2 -->|why?| W4
  W4 -->|why?| R3
  P -->|why?| W5
  W5 -->|why?| W6
  W6 -->|why?| W7
  W7 -->|why?| R1
  P -.->|why so bad?| W8
  W8 -->|why?| W9
  W9 -->|why?| R4
  class P problem
  class R2,R3,R1,R4 root
  classDef problem fill:#fdecea,stroke:#c2362f,stroke-width:2px,color:#4a1210
  classDef root fill:#e7f5ec,stroke:#1f7a45,stroke-width:2px,color:#0f3a20,font-weight:bold
  classDef open fill:#fff4d9,stroke:#9a6200,stroke-dasharray:5 4,color:#3f2a00
```

- **Problem:** Runner v0.124.0 was released from a main commit whose lint failed, and two repos ran a red main
  - **Why?** runner#142, cli#120 and infra#410 merged while their checks had failed or were still running _Evidence: runner#142 lint FAILURE 04:50:48Z, merged 04:51:02Z; cli#120 merged 04:50:48Z, Verify FAILURE 04:51:07Z; no `auto_merge_enabled` event in either timeline; infra#410 merged 04:51:30Z, traefik build FAILURE 04:51:39Z_
    - **Why?** The merging session did not wait for checks, and GitHub let the merge through _Evidence: runner#143 also merged at 05:03:25Z, 65 s before its lint finished_
      - **Why?** echopoint-runner, echopoint-cli and infra have no ruleset or branch protection that requires a check on main _Evidence: `rulesets` returns `[]` and `branches/main/protection` answers 'Branch not protected' on runner and CLI; infra has no required checks; the workspace AGENTS.md lists only echopoint, anchor and atelier as requiring `ci-ok`_
        - **Why?** Required checks exist only on three repos; runner, CLI and infra, which release or build on every main push, have none → **Root cause R2** (fixed by A2)
      - **Why?** The merge rule tells agents to use `gh pr merge --auto`, which merges at once in a repo with no required check _Evidence: Workspace AGENTS.md Git and delivery section_
        - **Why?** The agent merge procedure relies on a required check that some repos do not define, and says nothing for those repos → **Root cause R3** (fixed by A3)
  - **Why?** The Release workflow tagged v0.124.0 although main CI failed _Evidence: release.yml triggers on `push: branches: [main]` with no dependency on Go Build and Test; v0.124.0 points at 4ba637b_
    - **Why?** Releases and CI are two independent push workflows; only the image build waits for lint and tests _Evidence: go.yml `docker-push` needs `[lint-runner, tests-runner]`; release.yml `create-tag` needs nothing_
      - **Why?** The 2026-11-19 postmortem added a guide line instead of a guard, and its action A2 stayed open past 2026-12-03 _Evidence: [2026-11-19 postmortem](http://nanostack-dev-1340p:4320/postmortems/01a1f505-e0d3-71f2-9580-c6f61f2bb39a) A2 owner runner maintainers, due 2026-12-03; AGENTS.md: 'The tag does not wait for tests'_
        - **Why?** A runner or CLI release tag does not depend on a green main CI, and its fix was left to a human with no follow-up → **Root cause R1** (fixed by A1)
  - **Why so bad?** The red main ran 75 min unnoticed and was found only by a routine read
    - **Why?** No alert fires on a failed runner or CLI main CI run _Evidence: A4 of the 2026-11-19 postmortem (CI owners, due 2026-12-03) is open; the Mattermost ci-cd channel holds no post for run 48231563799 (its newest post is a 2026-12-07 disk alert)_
      - **Why?** Main CI failures in release-on-push repos have no detection outside the routine's six-hourly read → **Root cause R4** (fixed by A4)

## Root causes

- **R2** Required checks exist only on three repos; runner, CLI and infra, which release or build on every main push, have none
- **R3** The agent merge procedure relies on a required check that some repos do not define, and says nothing for those repos
- **R1** A runner or CLI release tag does not depend on a green main CI, and its fix was left to a human with no follow-up
- **R4** Main CI failures in release-on-push repos have no detection outside the routine's six-hourly read

## Contributing factors

- Go 1.27.5's golangci-lint enables the `modernize` `embedlit` analyzer; the bump PRs did not run lint before they were opened.
- The same session merged Go 1.27.5 bumps in six repos within ten minutes, so each repo got seconds of attention.
- A runner tag is consumed by `go get` in echopoint and echopoint-cli; a tag with no image looks normal there.
- The same agent-merges-over-running-checks class showed on echopoint#1063 (2026-12-02, [postmortem](http://nanostack-dev-1340p:4320/postmortems/01a23435-4ffa-7baa-87b9-1672a3f5642c), A6 'drop the admin bypass or make agents merge with --auto', due 2026-12-07, open).

## Lessons learned

### What went well

- The image build and deploy already wait for lint and tests, so no runner service ran the red commit.
- The lint findings were fixed in 12 minutes and v0.125.0 superseded the bad tag.

### What went wrong

- The 2026-11-19 postmortem left the release gate as a human action and only added a guide line; the same class came back in 20 days.
- Agents merged in repos with no required check without waiting for the checks.

### Where we got lucky

- The failure was lint only: the code compiled and the tests were not reached, so v0.124.0 was very likely safe to use.
- No consumer pinned v0.124.0 in the 11 minutes it was the newest tag; cli#122 pinned v0.126.0 later.
- The CLI bump was a `chore` commit, so the CLI Release cut no tag from its red commit; a `fix:` commit would have released a CLI binary.

## Action items

| ID | Action | Type | Owner | Due | Status | Ticket | Fixes |
|---|---|---|---|---|---|---|---|
| A1 | Run Release only after Go Build and Test succeeds on the same main commit (`workflow_run`, head_sha); same for the CLI's Go Build and Lint | prevent | echopoint-investigation routine (runner draft); echopoint-cli maintainers (CLI, action-tag question) | 2026-12-12 | in progress | [echopoint-runner#145 (REVIEW draft)](https://github.com/nanostack-dev/echopoint-runner/pull/145) | R1 |
| A2 | Add rulesets on echopoint-runner, echopoint-cli and infra main that require their lint, test and build checks | prevent | repository admins | 2026-12-12 | open |  | R2 |
| A3 | Workspace AGENTS.md: in a repo with no required check, wait for `gh pr checks --watch` to pass before merging | process | echopoint-investigation routine | 2026-12-09 | done | [nanostack-workspace#34, echopoint-runner#146](https://github.com/nanostack-dev/nanostack-workspace/pull/34) | R3 |
| A4 | Post a failed runner main CI run to Mattermost ci-cd (drafted as `alert-main-failure` in echopoint-runner#145; needs repository secret `CI_CD_MATTERMOST_WEBHOOK_URL`). Same for echopoint-cli | detect | echopoint-investigation routine (draft); repository admins (secret) | 2026-12-16 | in progress | [echopoint-runner#145](https://github.com/nanostack-dev/echopoint-runner/pull/145) | R4 |

## Responders

- **Detection and write-up**: Nanostack routine (echopoint-investigation)

## Messaging

### Internal

Runner v0.124.0 was tagged from a lint-red main after runner#142 and cli#120 merged over failing lint. Nothing deployed it and no consumer pins it. Do not pin v0.124.0; use v0.125.0 or later.

### Customers

None: no customer impact.

## Supporting information

- [Atelier](http://nanostack-dev-1340p:4320/postmortems/01a25970-1d2e-7b7a-a1bd-c169f059c8f7)
- [Previous postmortem (2026-11-19 rejected lease race)](http://nanostack-dev-1340p:4320/postmortems/01a1f505-e0d3-71f2-9580-c6f61f2bb39a)
- [Red runner main run](https://github.com/nanostack-dev/echopoint-runner/actions/runs/48231563799)
- [echopoint-runner#142](https://github.com/nanostack-dev/echopoint-runner/pull/142)
- [echopoint-cli#120](https://github.com/nanostack-dev/echopoint-cli/pull/120)
- [echopoint-runner#145 (REVIEW draft)](https://github.com/nanostack-dev/echopoint-runner/pull/145)
- [2026-12-02 sandbox postmortem (A6 merge over running check)](http://nanostack-dev-1340p:4320/postmortems/01a23435-4ffa-7baa-87b9-1672a3f5642c)
- [infra#410](https://github.com/nanostack-dev/infra/pull/410)
- [echopoint-runner#146 (postmortem files)](https://github.com/nanostack-dev/echopoint-runner/pull/146)
