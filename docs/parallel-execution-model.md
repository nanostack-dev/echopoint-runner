# Parallel Execution Model

This document explains how parallel flow execution works in `echopoint-runner`.

## Core Rule

- A node starts as soon as all of its own predecessors have finished. It never waits for unrelated
  nodes: a slow node (a 20-second `delay`, a long `webhook_wait`) holds only its own successors.
- A node reads the outputs of every node that finished before it started, through a read-only
  `OutputView` snapshot taken when it starts.
- It cannot observe sibling in-flight updates.
- Only the scheduler loop touches the execution state. A node's goroutine runs the node and hands
  its result back; the loop commits the outputs and unlocks the successors.

## Example Flow

```mermaid
graph LR
    I[initialInputs]
    A[branch-1]
    B[branch-2]
    C[branch-3]
    D[branch-4]
    E[branch-5]
    F[branch-6]
    J[join]

    I --> A
    I --> B
    I --> C
    I --> D
    I --> E
    I --> F

    A --> J
    B --> J
    C --> J
    D --> J
    E --> J
    F --> J
```

## Scheduler Loop

```mermaid
flowchart TD
    S[Start ready nodes that are not running] --> V[Each gets an OutputView of outputs committed so far]
    V --> W[Wait for the next node to finish]
    W --> C[Commit its copied outputs]
    C --> D[Decrease its successors' dependency counts]
    D --> S
```

## Safe Visibility Model

```mermaid
sequenceDiagram
    participant Engine
    participant A as Node A (fast)
    participant B as Node B (slow)
    participant State as Committed Outputs
    participant A2 as Child of A

    Engine->>A: start with a snapshot
    Engine->>B: start with a snapshot
    A-->>Engine: result
    Engine->>State: commit A's copied outputs
    Engine->>A2: start now, with a snapshot that includes A
    Note over B: still running; A2 does not wait for it
    B-->>Engine: result
    Engine->>State: commit B's copied outputs
```

## After a Failure

A failure skips only what depends on it. Every on_success node downstream of the failed node is
skipped with `dependency_failed`, naming the step that failed, and the skip cascades through that
subtree. A node below several failed steps names each of them once, in edge order:
`Skipped because steps "a" and "b" failed`; with one, the message stays
`Skipped because step "a" failed`. It names at most three, then says
`steps "a", "b", "c" and others failed`: every skipped node copies its predecessors' causes, so an
uncapped list grows with failed steps times skipped steps
([`maxNamedFailures`](../pkg/engine/execution.go)). Recording a skipped node always completes its scheduler dependencies,
including during the always phase; there is no separate non-cascading skip mode.
Every other branch keeps starting nodes, so one run reports a verdict for each
independent case. The flow still ends failed.

An on_success node that reads a value that is absent (an input or an output without that field) fails
before it runs. It is a failed step like any other: `node.started`, `node.failed`, a result with
`error_code` `NODE_INPUT_VALIDATION_FAILED`, and a message that names the reference and what should
have given it, such as `Step "Health" needs {{ghpush.ref}}, but the run input "ghpush" has no "ref"`
([`failMissingInput`](../pkg/engine/execution.go)). Its `on_failure` target and the always nodes run.
An always node in the same case is not executed either, but it is usually skipped, as described below.

Every failed step has a result. A node that returns an error without one gets a failed result of its
kind with code `NODE_FAILED` ([`failedResult`](../pkg/engine/execution.go)), because a transport that
finds no result reports the step as completed. A panic in a node is a runner defect: it fails that
step with the same code and a generic message, logs the masked panic and stack at error, and leaves
the other steps, the cleanup and the other runs of the process going. A step the run's deadline or
lease cuts fails too, a `delay` with `DELAY_CANCELLED` and an `sse` stream with `SSE_FAILED`; only the
stream's own `timeout_ms` ends it cleanly. A loop with `continue_on_error` fails too: it collects the
errors of its items, not the end of the run.

A node that fails an assertion keeps the outputs its response still yields. An always node that
cleans up, such as `DELETE /widgets/{{create-widget.widgetId}}`, therefore still has the id.

The always phase starts once the main phase is idle. It runs each always node whose inputs exist and
skips the others with the reason that names the missing producer. One case is a failure instead: the
producer passed, and it does not declare the output the node reads. That is a mistake in the
flow, such as a typo in `{{create.resourceId}}`, so the node fails with `NODE_INPUT_VALIDATION_FAILED`
without being executed, and the run is not green
([`undeclaredOutputRef`](../pkg/engine/skipped.go)). A declared output that is empty this time, such as
`{{list.items.0.id}}` with no item, stays a skip. An always node that reads a step
the failure skipped (for example an `on_failure` handler that reads `{{lookup.id}}` after `create`
failed and skipped `lookup`) gets `dependency_skipped` and
`Skipped because it reads step "lookup", which was skipped because step "create" failed`: the failure
is why the handler was meant to run, so it does not explain the skip
([`describeSkipCause`](../pkg/engine/skipped.go)). Earlier runner releases gave that
always node `dependency_failed` and named the failed step, so a check of `skip_reason` on an always
step must accept `dependency_skipped` once the runner is upgraded. An on_success node placed after an
always node (for example `delete → verify-gone`) runs in this phase once its own predecessors
succeeded.

A run that reaches its deadline leaves no time for its always steps, unless the transport sets that
deadline with [`WithTimeLimit`](../pkg/runner/runner.go) and gives them a grace. The always phase then
keeps going until the grace ends, so the rollback of a deploy the deadline cut is still sent, and one
under way is not cut ([`alwaysPhaseContext`](../pkg/engine/cleanup.go)). A run whose deadline cut a step
still fails. A run stopped for another reason, such as a lost lease, sends no cleanup: another runner
may already hold it. The bodies of loop, poll and module steps follow the same rule; a poll's own
`timeout_ms` still ends its body, and a module reached after the deadline cleans nothing up because it
did nothing. The self-hosted runtime sets no run deadline and does not use this option.

### Failure edges (`on_failure`)

An edge of type `failure` (what a flow file's `on_failure` compiles to) is live only when its source
fails. When the source succeeds, or is skipped (for example because an earlier step failed), the edge
is dead. A node whose every incoming edge is dead is skipped with `routed_away_by_branch` and the
message `Skipped because step "<source>" did not fail; this step runs only on its failure`. Nodes
reached only through it are skipped too; like nodes below a routed-away branch arm, they carry no
routing reason of their own (an always node gets `not_reachable_after_main_phase`). A node also reached by a live edge (a `next`/success edge,
or another failure edge whose source failed) still runs. When one source has both a failure and a
success edge to the same node, the success edge keeps it live. The engine judges a failure edge only
once its source has ended ([`edgeDead`](../pkg/engine/execution.go)).

In a chain of self-cleaning steps, only the failed step's own `on_failure` runs:

| Outcome | `create-org --on_failure--> drop-key` | `workspace --on_failure--> undo-org` |
| --- | --- | --- |
| Every step succeeds | skipped | skipped |
| `create-org` fails | runs | skipped (`workspace` was skipped, not failed) |
| `workspace` fails | skipped | runs |

Before this rule, the always phase ignored the edge type, so an `on_failure` target ran after a
successful source as well.

`aborted_after_failure` is no longer produced. Executions recorded before this change may still carry
it.

### Branch conditions

A `branch` case whose condition cannot be evaluated, for example because the value has no field at its
`json_path`, counts as no match: flows rely on that to test for an optional field. The result lists it
in `unevaluated_cases` (`index`, 0-based, and `reason`, which never quotes the value), so a typo in a path is visible instead of
quietly sending every run to the default ([`BranchExecutionResult`](../pkg/node/types.go)).

## Why `OutputView` Exists

Before the fix, `ExecutionContext.AllOutputs` was a mutable nested map. That created a correctness risk in parallel execution because a node could accidentally mutate shared engine state.

Now the engine passes a read-only snapshot view instead:

```mermaid
flowchart LR
    S[Engine committed state\nmap[nodeID][outputKey]value] --> O[OutputView snapshot]
    O --> A[Node A]
    O --> B[Node B]
    O --> C[Node C]

    A -. cannot mutate .-> S
    B -. cannot mutate .-> S
    C -. cannot mutate .-> S
```

## Behavioral Guarantees

- Independent siblings do not need to see each other's updates.
- If a node must see another node's output, that relationship must be expressed as a dependency
  edge. Without the edge, whether the output is visible depends on timing.
- A node's outputs are published when it finishes, not at a barrier shared with its siblings.
- Committed outputs are copied before being stored.

## Practical Consequence

The engine behaves like an event-driven DAG executor:

1. start every node whose predecessors have finished,
2. commit each result as it arrives,
3. unlock dependent work immediately,
4. never expose live mutable shared output state to running nodes.
