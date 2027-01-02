# Implemented architecture

The live engine is in `pkg/engine`, `pkg/node` and `pkg/flow`, supported by `pkg/spi`, `pkg/runner`, `pkg/dynamicvars`, `pkg/executionevents` and `pkg/jobrunner`. These exported packages are consumed by Echopoint, its cloud worker and the CLI.

`cmd/runner` starts a long-lived process by default, with `serve` as its explicit equivalent; `ephemeral` invokes `pkg/ephemeral`. The long-lived path reads [configuration](../../internal/config/config.go), runs `internal/runtime`, and talks to the control plane through `internal/controlplane`. When configured, it first joins the operator's Tailscale tailnet and installs that dialer for flow step targets ([tailnet](tailnet.md)). `cmd/runner` is its own Go module so the Tailscale client stays out of the `go.mod` that consumers inherit. The CLI embeds the execution library rather than starting the runner binary.

The runtime heartbeats every claimed Job. Each Job runs on its own cancellable context; when a heartbeat answers `rejected` (the lease expired or the control plane already failed the execution), the runtime cancels that context, so in-flight HTTP calls and delays abort and later requests are never sent. A rejected Job sends no completion. A runtime with one Job, as the CLI has, sends its heartbeats with the Job token: 401 `INVALID_JOB_TOKEN` then means `rejected`. When the control plane refuses the progress events of a Job (401, 409 `RUNNER_JOB_EVENT_REJECTED` or 404 `RUNNER_JOB_NOT_FOUND`), for example because a member stopped the run, the runtime sends one heartbeat at once instead of waiting for the next one. The refused events alone do not end the run. A call of a [`run_tests` node](run-tests-node.md) that gets 401 `INVALID_JOB_TOKEN` or 404 `RUNNER_JOB_NOT_FOUND` rejects the Job at once.

A runner told to stop (`SIGTERM`) claims nothing more and finishes the runs it holds, up to `ECHOPOINT_SHUTDOWN_GRACE_PERIOD` (45 s by default). It keeps sending heartbeats until the last one has reported, because the control plane fails a run whose lease (30 s) is not renewed. A run that outlives the grace period ends with the process: its cleanup steps do not run, and the control plane fails it when the lease expires.

When the run ends, the runtime flushes the remaining progress events and then completes the Job ([`completeJob`](../../internal/runtime/runtime.go)). Each of the two steps retries a transient failure (a 5xx, 429, edge 404, network error or request timeout) through [`controlplane.RetryTransient`](../../internal/controlplane/retry.go): the wait starts at 200 ms and doubles to 5 s, less up to half at random. Each step has its own 60 s budget, and each attempt its own `RequestTimeout`. An edge 404 is one whose body carries no API error code: the proxy answers it while routes churn during a redeploy. Any other answer stops at once; for example, a 409 means the Job is no longer this runner's to complete, and a 404 with a code (`RUNNER_JOB_NOT_FOUND`, `EPHEMERAL_JOB_NOT_FOUND`) means the Job row is gone, for example after a workspace delete during the run. The same rule sets the claim and heartbeat log level, so a coded 404 there logs at error on the first failure. The Job stays active until completion returns, so heartbeats keep renewing the lease while it retries. The control plane refuses a completion once the lease has expired, so a full outage longer than the lease TTL (30 s) still loses the result. Every control-plane request shares one HTTP/2 connection, so [`controlplane.Liveness`](../../internal/controlplane/client.go) bounds a silent one below the lease: the client sends a PING after 10 s without a frame and closes the connection when no answer comes within 5 s, which fails the requests on it so the retry opens a new connection. Without it, a stalled path to the edge held each claim, and would hold each heartbeat, for the full 45 s request timeout ([postmortem](../postmortems/2026-12-01-runner-claim-stalled-edge-connection.md)). A completion that landed but whose response was lost is safe to repeat on the job-token path (`pkg/jobrunner`), which recognises the same body. On the runner-API-key path the repeat answers 409 `RUNNER_JOB_COMPLETION_REJECTED`, although the Job is already complete.

```mermaid
flowchart LR
    CP[Echopoint control plane] --> RT[Long-lived runtime]
    RT --> Engine[Live engine]
    Caller[CLI or ephemeral caller] --> Engine
    Engine --> Result[Execution events and flow result]
    Result --> CP
```

The control plane owns API authentication, tenancy and the accepted SSE/progress shape. Exported event/result changes require coordinated consumer contracts and tests. The consumer repository is [Echopoint](https://github.com/nanostack-dev/echopoint), with `cmd/http/openapi.yaml` as its API schema; its source need only be checked out for coordinated contract work.

A node result JSON cannot encode (a NaN, for example) is reported without its values, keeping its identity, error and skip reason ([`encodableResult`](../../internal/runtime/event_reporter.go)). Kept whole, the event would fail every later flush, and the control plane refuses a completion with 409 `RUNNER_JOB_COMPLETION_OUT_OF_SYNC` while events are missing.

Event processing is idempotent because delivery may repeat. Node `data` keys use snake_case and match the consumer's `*NodeData` schemas; unknown JSON fields may be silently dropped. Preserve failure/skip reasons, result JSON and progress semantics across API refactors.

The [parallel execution model](../parallel-execution-model.md) owns scheduler/output visibility details, [template references](template-references.md) owns reference and path resolution, [dynamic template variables](../dynamic-template-variables-reference.md) owns generated variable semantics, and [ephemeral mode](../ephemeral-mode.md) owns its transport/result contract.

HTTP request and SSE execution carry their private exchange data in named structs,
so result construction uses the same request/response or stream state throughout
the pipeline. These structs are not serialized. Exported execution-result shapes
and JSON keys remain the consumer contract. Failed-result constructors share only
identity, inputs, error pointers and timestamps; each node still chooses its own
error code and message (including request `UserError` handling, SSE's `SSE_FAILED`
code, and poll-specific codes and assertion outcomes).

A request or SSE transport failure becomes a `UserError` in
[`classifyRequestError`](../../pkg/node/request_error.go), with a stable code
(`DNS_RESOLUTION_FAILED`, `REQUEST_TIMEOUT`, `CONNECTION_REFUSED`, `TLS_ERROR`,
`CONNECTION_FAILED` or `REQUEST_FAILED`) and a message that names only the host.
Its cause is the transport error without Go's `*url.Error` wrapper. So the error
text of the `node.failed` event and the execution error message, such as
`Connection refused by api.example: dial tcp …: connect: connection refused`,
keeps the transport detail and never repeats the target URL, which Go writes
with its own escaping.

The engine owns terminal failure logging and chooses severity from `spi.UserError`
with `SafeErrorMessage`, node identity and flow identity. A failure from the
user's target or a condition they configured is a `UserError` where it is created:
an SSE stream refused (non-2xx) or cut by the target, a poll whose exit condition
never holds or whose `timeout_ms` elapses. A module flow missing from the
referenced flows stays a runner fault, because the control plane refuses to launch
a run whose module flow does not exist. Extractors and SSE result
constructors return failures without repeating that record. Best-effort output
extraction after an assertion failure logs unavailable output names at Debug.
Recovery/fallback, continued-loop, per-event SSE and cancellation diagnostics keep
their own existing policies because those branches handle the outcome locally.

A failed assertion fails its node with `ASSERTION_FAILED` and a message for the
reader, built in one place ([`EvaluateAssertions`](../../pkg/node/assertion_eval.go)).
The message counts assertions from 1 and names what the extractor read (a JSON
path, a header name, a query parameter, an HTML selector or a regex pattern)
when it has such a target:

- `assertion 2 failed: json_path $.status equals expected=sold actual=available`
- `assertion 1 failed: status_code equals expected=404 actual=200`
- `assertion 2 (json_path $.status equals) evaluation error: <error>` when the
  extractor or operator cannot evaluate.
- `assertion 1 failed: json_path equals; the values are left out, …` when the node
  has a secret that is [masked by name only](secret-redaction.md#learned-values).

The `index` of each entry in `assertion_results` stays 0-based, so `assertion 2`
in a message is the entry with `index` 1 (an sse node's entries carry the event
index instead). Consumers read the structured result; a consumer that matches the
message text must not depend on the position number.

An sse node runs its assertions once per event. A stream that ends or times out
without any event leaves them nothing to check, so the node fails with
`SSE_FAILED` ([`noEventMessage`](../../pkg/node/sse_node.go)). Set
`allow_no_events` where silence is a valid answer, such as "no error event in
this window": the node then passes with `count` 0, and an event that does arrive
is still checked. A node without assertions, or with `stop_on_assertion_failure`
off, passes either way.

## Control-plane calls

[`internal/controlplane`](../../internal/controlplane/client.go) makes these calls. A self-hosted runner authenticates with `X-Api-Key` and `X-Organization-Id`; a one-shot Job ([`pkg/jobrunner`](../../pkg/jobrunner/jobrunner.go)) uses `X-Job-Token`.

| Call | Purpose | Trace headers |
| --- | --- | --- |
| `POST /runner/jobs/next` | Claim a Job (self-hosted only) | none |
| `POST /runner/jobs/heartbeat` | Renew the leases of every active Job | none: it covers several Jobs |
| `POST /runner/jobs/{id}/events` | Send progress events | the Job's |
| `PUT /runner/jobs/{id}/nodes/{nodeId}/video` | Upload the [video](browser-node.md#video) of a browser node, before the event of the node | the Job's |
| `PUT /runner/jobs/{id}/nodes/{nodeId}/downloads/{step}` | Upload a file that a page [downloaded](browser-node.md#downloads), before the event of the node | the Job's |
| `POST /runner/jobs/{id}/complete` | Report the final status and result | the Job's |
| `POST /runner/jobs/{id}/discard` | End the Job of an [unrecorded run](unrecorded-jobs.md), in place of events, video and complete | the Job's |
| `PUT`, `GET`, `DELETE {run_tests.url}/{nodeId}` | Start, read and stop the tests of a [`run_tests` node](run-tests-node.md), with `X-Job-Token` | the Job's |
| `GET {webhook.requests_url}` | Webhook wait reads captured requests with `X-Job-Token` | the Job's |

## Runner labels

`ECHOPOINT_RUNNER_LABELS` (comma-separated, each `^[a-z0-9][a-z0-9-]{0,62}$`, at most 16) is sent as `labels` on every self-hosted claim ([`config.RunnerLabels`](../../internal/config/config.go)). The control plane hands a runner only jobs whose flow's runner labels are all among them. A runner without labels omits the field, which the control plane reads as `default`, the label every flow without runner labels needs: so a runner declaring only `dev-network` never takes an ordinary job, and one that should take both declares `default,dev-network`. Echopoint owns the matching rule ([runner labels design](https://github.com/nanostack-dev/echopoint/blob/main/docs/design/runner-labels/design.md)). Ephemeral claims carry no labels.

A runner started with `ECHOPOINT_BASH_ENABLED=true` also declares the capability `bash_node` on every claim; the control plane hands a job with a `bash` node only to such a claim ([bash node](bash-node.md)). `ECHOPOINT_BROWSER_ENABLED=true` does the same with `browser_node`, `browser_page_settings` for its page settings, `browser_video` for its video `browser_page_errors` for `fail_on_page_errors` and `browser_session` for its session, for a job with a `browser` node ([browser node](browser-node.md)).

A claim may carry `trace_context`: `{"traceparent": "...", "tracestate": "..."}` (W3C Trace Context). Old control planes omit it. The runner keeps it on the claimed Job (`ClaimedJob.TraceContext`, or `jobrunner.Job.TraceContext` for a caller that claims itself) and sends `traceparent`, plus `tracestate` when non-empty, on that Job's calls above. A `traceparent` that does not match `^[0-9a-f]{2}-[0-9a-f]{32}-[0-9a-f]{16}-[0-9a-f]{2}$` is dropped with its `tracestate`; a `tracestate` longer than 512 bytes or with non-printable bytes is dropped. The runner has no OpenTelemetry SDK or exporter: it runs on customer machines that cannot reach the collector, so it only copies headers. Requests that nodes send to flow target URLs never carry these headers.
