# Error coverage

What each step kind does in each error case, and which test holds it. Update the row when you add a kind, a case or a test. Read a gap as "no test holds this", not as "broken"; the text says what the code does today.

## By step kind

✓ a test holds it. ○ no test. – does not apply. Every kind takes "missing value" from the engine, not from the node.

| Kind | Missing value | Null or wrong type | Its own timeout | The run stops | Huge or not text | Network or target breaks |
|---|---|---|---|---|---|---|
| `request` | ✓ | ○ null writes `<nil>` | ✓ | ✓ | ✓ | ✓ |
| `sse` | ✓ | ○ null writes `<nil>` | ✓ | ✓ | ○ a line over 1 MiB fails | ✓ cut stream; ○ DNS, TLS |
| `webhook_wait` | ✓ | ✓ | ✓ | ✓ | ○ no size limit on the answer | ✓ 401, 404, 5xx, mute; ○ a 200 that is not JSON fails at once |
| `email_wait` | ✓ | ✓ | ✓ | ✓ | ✓ reported text is cut | ✓ as `webhook_wait` |
| `bash` | ✓ | ✓ object; ○ null | ✓ | ✓ | ✓ | – |
| `postgres` | ✓ | ○ | ✓ | ✓ before it starts; ○ during a query, reported as a timeout | ✓ rows; ○ one huge value | ✓ refused, cut; ○ DNS, TLS |
| `redis` | ✓ | ○ | ✓ | ✓ before it starts; ○ during a read, which waits for `timeout_ms` | ○ no size limit on the reply | ✓ refused, cut; ○ DNS, TLS |
| `loop` | ✓ | ✓ | – | ✓ | ○ keeps every iteration's outputs | – |
| `poll` | ✓ | ✓ counts as not met | ✓ | ✓ | ○ | – |
| `module` | ✓ | ○ | – | ✓ | ○ | – |
| `branch` | ✓ | ○ a condition that errors counts as no match | – | – | ○ | – |
| `set_variable`, `assert` | ✓ | ○ null writes `<nil>` | – | – | ○ | – |
| `delay` | – | – | – | ✓ | – | – |

Where the tests are:

- Missing value: [`missing_input_test.go`](../../pkg/engine/missing_input_test.go).
- The run stops, one case per kind: [`cancelled_steps_test.go`](../../pkg/runner/cancelled_steps_test.go).
- DNS, TLS, refused, silent, cut and unreadable answers: [`target_failures_test.go`](../../pkg/runner/target_failures_test.go).
- A failure inside a loop, poll or module body, with its handler and cleanup: [`failure_in_body_test.go`](../../pkg/runner/failure_in_body_test.go).
- The rest is in the `_test.go` file next to each node in `pkg/node`, and in `it/` for postgres and redis.

## For the whole run

| Case | State |
|---|---|
| Several failures at once, a failing handler, missing values, panics, in any flow shape | ✓ [`random_flows_test.go`](../../pkg/engine/random_flows_test.go) draws 3000 flows and checks that each run ends, each step has one result, handlers and cleanup run, and the run passes only when no step failed |
| A step breaks without a result, or panics | ✓ [`failed_result_test.go`](../../pkg/engine/failed_result_test.go) |
| The control plane fails during a completion or the last flush | ✓ `runtime_test.go`, `event_reporter_test.go` in `internal/runtime` |
| The control plane takes the lease back | ✓ `runtime_test.go` |
| The control plane is mute while events are sent | ○ once 16 events wait, each new one holds its step for up to `ECHOPOINT_REQUEST_TIMEOUT` (45 s) |
| A secret input in an error, an output or a log | ✓ `pkg/runner/*redaction*_test.go`, `secret_output_test.go`; base64 and short leaves are [documented limits](../technical/secret-redaction.md) |
| The runner is told to stop during a run | ✓ `shutdown_test.go` in `internal/runtime` |
| The runner is killed | – the control plane fails the run when its lease expires; no cleanup runs |

## Open behaviour questions

These are choices, not defects to fix in passing:

- The run's deadline stops its cleanup too: an `always` step or an `on_failure` rollback starts with an ended context and sends nothing.
- An `sse` step with checks passes when it receives no event, whether the server is silent, closes the stream or answers with a page.
- An `always` step skipped for a missing value leaves the run green when nothing else failed.
- A null value is written `<nil>` in a URL, a query, a command or a check.
- A body of type `application/problem+json` (any `+json`) is read as text, so a JSONPath check on it fails.
- A `branch` condition that cannot be evaluated takes the default path without a word.
