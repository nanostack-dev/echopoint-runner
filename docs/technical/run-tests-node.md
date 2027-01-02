# Run tests node

A `run_tests` node (`spi.KindRunTests`, [`pkg/node/run_tests_node.go`](../../pkg/node/run_tests_node.go)) runs test flows and waits for their verdict, for example after a deploy. Each test is a run of its own. Echopoint chooses, checks, starts, counts and stops the tests; the runner asks for them and waits.

```mermaid
sequenceDiagram
    participant R as Runner
    participant E as Echopoint
    R->>E: PUT {run_tests.url}/{node id}
    E-->>R: running, 0 of 3 passed
    loop until the tests end or timeout_ms
        R->>E: GET (Echopoint also starts the next tests)
        E-->>R: running, passed, failed or cancelled
    end
    R->>E: DELETE after a timeout, a cancelled run or an error
```

## Data

The runner reads only `timeout_ms`: 1000 to 3600000, 600000 by default. A run with a time limit, as a Cloud run has, ends the wait earlier when the limit comes first: it keeps 15 s for the stop and the steps after a failure, or a tenth of the time left when that is less. The message then names the time that applied. Echopoint reads the other fields, such as `tags` and `flow_ids`, from its own copy of the flow, so a runner cannot ask for other tests than the flow names. [Flow files](flow-files.md#run-tests-steps) list them all. No field is a template.

## Calls

- Launch injects `run_tests.url`, the base address of the tests of this run. The runner adds the escaped node id.
- The calls carry the job token (`X-Job-Token`) and the Job's trace context, never the runner's API key. They share the connection, the [liveness checks](architecture.md) and the retry rule of the other control-plane calls ([`controlplane/tests.go`](../../internal/controlplane/tests.go)).
- A passing fault (a 5xx, 429, edge 404, cut connection or stream, or silent server) is retried until `timeout_ms` is over. The wait is the usual backoff, or longer when `Retry-After` asks for it. `PUT` is idempotent, so a repeat after a lost answer finds the tests that already started.
- The runner waits 1 s before a read, then twice as long after each read that finds no test ended, up to 3 s. A test that ended makes room for the next one, which only a read starts, so the wait goes back to 1 s.
- An answer may have at most 4 MiB.
- `DELETE` has 15 s of its own, retries included, and does not end with the context of the run. When it gets no answer, Echopoint stops the tests once it sees the run end.
- When `timeout_ms` is over before the `PUT` has its answer, Echopoint can store the tests after the first `DELETE`. So the runner repeats a `DELETE` that gets `TESTS_NOT_STARTED`, within the same 15 s.
- 401 `INVALID_JOB_TOKEN` or 404 `RUNNER_JOB_NOT_FOUND` means that Echopoint ended the run, for example because a member stopped it. The runtime then [rejects the Job](architecture.md) as after a rejected heartbeat ([`runtime/tests.go`](../../internal/runtime/tests.go)): no cleanup or `on_failure` step starts, and no completion is sent.

## Result

The outputs are `total`, `passed`, `failed` and `tests`, also when the node failed, and assertions and declared outputs read them as a body (`$.passed`). Each entry of `tests` has `flow_id`, `flow_name`, `workspace_id` and `status`, and `execution_id`, `started_at`, `duration_ms` and `error_message` when Echopoint sends them.

| Code | Meaning |
| --- | --- |
| `TESTS_FAILED` | The tests ended and not all passed. The message names up to 3 of them, each name cut to 80 characters. |
| `TESTS_TIMEOUT` | The tests had not ended after `timeout_ms`, and were stopped. The message counts the tests that were queued, starting, waiting or running. When the answer to the stop says that the tests had already ended, their verdict counts instead. |
| `RUN_TESTS_UNAVAILABLE` | The run has no `run_tests.url` or job token, as a local run, or the node is inside a loop, a poll or a module. Also an answer that the runner does not understand, which it logs as a fault of its own: a 400, an unknown status, or `passed` when the counts do not say that every test passed. |
| `RUN_TESTS_STOPPED` | The run was cancelled or reached its time limit. |
| Any other | A refusal of Echopoint (409) with its own code and message, such as `TESTS_NOT_FOUND`. Nothing started. |

## Capability

Every claim declares `run_tests_node`. Echopoint hands a job with this node only to such a claim. A claim with a capability that the prod API does not know is refused, so the API value ships first ([testing](../development/testing.md)).

## Limits

- The waiting run keeps its slot. Tests that need the same self-hosted runner need a second slot there.
- A runner that restarts ends the wait after `ECHOPOINT_SHUTDOWN_GRACE_PERIOD` without a `DELETE`. Echopoint stops the tests when the lease of the run is over.

Tests: [`run_tests_node_test.go`](../../pkg/node/run_tests_node_test.go) (waiting rules on a fake clock), [`tests_test.go`](../../internal/controlplane/tests_test.go) (lost answers, outages and refusals over HTTP/1.1 and HTTP/2), [`run_tests_test.go`](../../internal/runtime/run_tests_test.go) (a whole job).
