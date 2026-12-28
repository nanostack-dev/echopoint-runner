# HTTP calls

Every node result lists the HTTP calls the node sent in `http_calls`, and every execution run through `runner.Run` enforces the HTTP call limit. The planned Echopoint projection uses these calls for execution analytics ([Echopoint ADR-0017](https://github.com/nanostack-dev/echopoint/blob/main/docs/adr/0017-execution-analytics-are-a-rebuildable-timescale-projection.md)).

## Recording

Request and SSE nodes record at the HTTP transport boundary, so each followed redirect counts as another call. Calls finish when their response body closes; response sizes include bytes read before a read error. A call after a [redirect](#redirects) keeps the sending node's original path template and has the host and method of its own request. Webhook-wait and webhook-expectation reads go to the control plane and are not recorded.

The engine runs each top-level node on a context carrying its own `httpcall.Collector` and, once the node returns, sets the collected calls on its result before the `NodeFinished` event. Loop, poll and module bodies run on that node's context, so their calls land on the top-level node: a loop's result holds every iteration's calls, a poll's every attempt's. Retry middleware runs inside the same context, so each attempt is a call. The calls therefore reach the control plane with the node result, through progress events and the completion's `execution_results`.

## Redirects

A request or SSE node follows a redirect only when its data has `follow_redirects: true`. With `false`, or without the field, the 3xx is the answer: a request node gives it as its result, with its status and `Location` header, and an SSE node fails on it, because it holds no stream. That is the same in a Cloud job, on a self-hosted runner, in ephemeral mode and in the CLI, and for a request node that an integration fills.

**This changed with the field.** Before it, only a Cloud job gave the 3xx. Every other runner followed, and still does until it is updated. After the update, a step that relied on following needs `follow_redirects: true`. When such a step does not have the field and one of its assertions or outputs fails on the 3xx, the error says so: `assertion 1 failed: status_code equals expected=200 actual=302. The server redirected to login.example.com and the step did not follow: set follow_redirects: true to follow redirects`. The text names only the host of the `Location`, and stays away when following would give the same 3xx, or when an assertion on the status passed and something else failed. A step with `follow_redirects: true` says it when it kept its body from another origin: `… actual=307. The server redirected to login.example.com and the step did not follow, because a request body is not sent to another origin`. A poll whose exit condition failed on the status of such a step in its body ends `POLL_CONDITION_NOT_MET` with the same sentence. A step that checks and extracts nothing passes with the 3xx, as with any status.

The policies are in [`internal/redirect`](../../internal/redirect/redirect.go). A step that follows does it by these rules:

| Case | What happens |
| --- | --- |
| Same origin: same scheme, host and port, or an upgrade from http to https on one host with default ports | The headers of the step go along |
| Any other origin, a subdomain, another port and https to http included | Only `Accept`, `Accept-Language` and `User-Agent` go along. The others stay behind for the rest of the chain, also when it comes back to the first host: the other origin chose that address |
| 303, or 301 and 302 after a `POST` | The next request is a `GET` without a body (a `HEAD` stays a `HEAD` after a 303) |
| 307 and 308, or 301 and 302 after another method | The next request keeps the method and the body. A body goes only to the same origin: to another one, the 3xx is the result |
| `Location` that is not an http or https address, or cannot be read | The 3xx is the result |
| More than 10 redirects | The node fails with `TOO_MANY_REDIRECTS` |

net/http's `Referer`, which holds the whole earlier URL, is never sent. A user and password in a `Location` are not used. All hops share the time limit of the node, each hop counts against the [limit](#limit), and each is dialed like the first request: through the tailnet on a runner that has one, and through the address check of a [Cloud job](#cloud-jobs), so a redirect to a private address is refused there. A connection that fails after a redirect names the host that failed and is retried by the table below, except that a request that may not be repeated is not sent again even when no connection was made: the first server has already answered it. An idempotency key makes a `POST` repeatable only within the origin, because it does not go along to another one.

Every claim declares the `follow_redirects` capability ([`controlplane.Capabilities`](../../internal/controlplane/client.go)), so the control plane can keep a job that sets the field from a runner that would ignore it.

Calls to the control plane (claims, progress, completions, video uploads, webhook and email polls) carry a key or a job token. They follow a redirect only within the origin of the API; any other 3xx is an error status. Pages of a browser node follow redirects as Chromium does.

## Transport retries

A request node sends a request up to three times when its connection fails before any response arrives, waiting 100 ms, then 200 ms, inside the node's timeout ([`request_retry.go`](../../pkg/node/request_retry.go)). Each attempt is its own call, so a recovered failure still shows in `transport_errors`.

| Failure | Retried for |
| --- | --- |
| Dial failure, such as a refused connection: no request left the runner | Every method |
| Connection reset or closed (`EOF`), or an HTTP/2 stream reset by the peer (`INTERNAL_ERROR`, `CANCEL`, `REFUSED_STREAM`, `NO_ERROR`), after the request was written | `GET`, `HEAD`, `OPTIONS`, `TRACE`, `PUT`, `DELETE`, and any request with an `Idempotency-Key` or `X-Idempotency-Key` header |
| Timeout, DNS, TLS, cancellation, HTTP call limit, any HTTP status | Never |

A `POST` or `PATCH` without an idempotency key is not resent after a reset: the target may already have run it, and a second send could create a duplicate. HTTP statuses and assertion failures are left to the flow. The motivating failures were Cloudflare connection resets that failed about 1% of the dev gate-flow runs in November 2026.

### SSE reconnects

An SSE node opens at most three connections ([`sse_reconnect.go`](../../pkg/node/sse_reconnect.go)). It reconnects after a retryable connect failure (a dial failure, or a reset for an idempotent request; never DNS, TLS or a timeout), and after a stream the transport cuts (a TCP reset, an HTTP/2 stream reset or an unexpected EOF) before `max_events`, `completion_event` or an assertion stopped it. The same table decides: a `GET` stream reconnects, a `POST` stream without an idempotency key does not. The waits are 100 ms, then 200 ms, and every connection shares the node's `timeout_ms`; the `retry:` field is ignored. A clean end of stream, an HTTP status, an assertion failure and the deadline never reconnect. Each connection is its own call.

What happens to the events already collected depends on whether the stream gave event ids:

| Stream | Reconnect | Events after the reconnect |
| --- | --- | --- |
| Every collected event had its own `id:` | Resume: sends `Last-Event-ID` with the id of the last dispatched event | Kept; an event whose id was already collected is dropped, so a server that ignores `Last-Event-ID` and replays is not counted twice |
| Any collected event had no id | Restart: sends no `Last-Event-ID` | Discarded with their assertion results; the node collects the new connection's events only |

An id counts only once its event is dispatched (the spec's rule): an id line of an event the cut left unfinished is forgotten, so the resume never skips that event. An event without its own id inherits the previous one, so its replay could not be recognised; that is why one such event forces a restart.

Restart fits servers that replay the stream on every connect, such as Echopoint's execution stream: it sends no ids, ignores `Last-Event-ID` and replays every stored event, then the live ones. On a live-only server without ids, a restart loses the events sent before the cut. A restart never runs when an event assertion already failed under `stop_on_assertion_failure: false`, because it would erase that failure; the node fails with `SSE stream read error` as before. After the last attempt the node fails with that error and the events it still holds: all of them after resumes, the last connection's after a restart. When `timeout_ms` elapses during a backoff, the failure stays the outcome: a cut ends as `SSE stream read error` with stop reason `eof`, and a connect failure keeps its own code, such as `CONNECTION_REFUSED`. Only a deadline reached while connecting or reading, with no cut before it, is the clean `timeout` stop.

The motivating failure was a gate run on 2026-11-19 whose SSE nodes failed on `connection reset by peer` from Cloudflare while the API logged the streams as 200. On 2026-12-27 a rollout of the API cut two streams, which Cloudflare passed on as HTTP/2 stream resets ([postmortem](../postmortems/2026-12-27-stream-reset-not-reconnected.md)).

## Format

Calls are grouped by sending node, method, host and path template ([`spi.HTTPCallGroup`](../../pkg/spi/http_call.go)). The fixed fields are stored once; the varying ones are parallel arrays where index `i` is call `i`, in start order.

```json
"fetch_each": {
  "node_type": "loop", "iterations": 4,
  "http_calls": [{
    "node_id": "get_item", "method": "GET", "host": "api.acme.com", "path_template": "/items/{item}",
    "started_at": "2026-10-11T14:00:03.120Z",
    "offsets_ms":     [0,   72,  140, 215],
    "durations_ms":   [70,  65,  72,  30000],
    "status_codes":   [200, 404, 200, 0],
    "response_bytes": [512, 40,  511, 0],
    "transport_errors": { "3": "timeout" }
  }]
}
```

| Field | Meaning |
| --- | --- |
| `node_id` | The node that sent the calls. Inside a body it is the body's node, not the node holding the group. |
| `host` | Resolved host, with its port when the URL names one; casing is preserved so secret-value redaction can match. |
| `path_template` | Path of the node's URL *before* resolution: `{{baseUrl}}/users/{{ id }}?x=1` gives `/users/{id}`. |
| `started_at`, `offsets_ms` | Start of the first call, and each call's start in milliseconds after it. |
| `durations_ms` | An SSE call lasts as long as the stream. |
| `status_codes` | `0` when no response arrived. A 4xx or 5xx is a failure the status already says, so it has no class. |
| `transport_errors` | Index to `dns`, `connect`, `tls` or `timeout`, only for calls without a response. An SSE deadline elapsing before the headers is `timeout`, although the node reports a normal stop. |
| `response_bytes` | Body size read; absent for SSE. |
| `remote_addresses` | `ip:port` each call connected to (`[ip]:port` for IPv6), `""` when it made no connection (a DNS failure, a refused Cloud address). Read from the connection, so a reused connection reports the address it was opened to. Runners before v0.140.0 leave it out. |

A group never holds the resolved URL, query string, headers or body.

## Observing calls

`runner.WithHTTPCallObserver(fn)` calls `fn` with an [`httpcall.Event`](../../pkg/httpcall/observer.go) when each call finishes: node, method, host without port, port (the connection's, else the URL's or its scheme's default), path template, remote IP, status, transport error, start, duration and response bytes. Run masks secret values in the host and path template before the observer sees them, as it does in results. The event never holds the query string, headers or bodies. The observer runs on the sending node's goroutine, so it must be quick and safe for concurrent use.

The self-hosted runtime installs one that logs a line per call at info, with the message `outbound http call` and these fields ([`call_log.go`](../../internal/runtime/call_log.go)):

| Field | Value |
| --- | --- |
| `org_id` | `ECHOPOINT_ORGANIZATION_ID` (the Nanostack log collector stores it as `organization.id`) |
| `execution_id`, `flow_id`, `job_id`, `node_id` | The claimed Job and the sending node |
| `http_method`, `target_host`, `target_port`, `path_template` | Method, host, port and path template |
| `remote_ip` | Remote IP, empty without a connection |
| `http_status`, `duration_ms`, `response_bytes` | Status (`0` without a response), duration, response bytes (absent for SSE) |
| `transport_error` | Transport error class, only without a response |

The keys avoid `status`, `method`, `duration` and `error`, which the API's request-log alerts read: a target's 503 must not count as an API 5xx.

Echopoint's Cloud worker logs the same message and fields, and the Echopoint API logs them for every call it records from any runner, so one query reads all three.

## Cloud jobs

A process with `CLOUD_JOB_ID` set (the Echopoint Cloud worker sets it) sends flow requests through [`clouddial.Client`](../../pkg/clouddial/dial.go). It resolves the host itself and refuses the call when any resolved address is in a reserved block of the IANA special-purpose registry: private (10/8, 172.16/12, 192.168/16, fc00::/7), loopback (127/8, ::1), link-local (169.254/16, fe80::/10, including the 169.254.169.254 metadata address), CGNAT (100.64/10), multicast, documentation and benchmark ranges, and IPv4-mapped forms of these. It then dials the addresses it checked, one after the other until one answers, each with an equal share of the time left, so a second DNS answer cannot swap in a local one. It keeps the connection for the job's next requests to the same host, and ignores proxy settings. Each hop of a [redirect](#redirects) that a step follows goes through the same check. Database steps refuse to run on a Cloud job (`databaseCloudJobError`).

## Limit

`runner.WithHTTPCallLimit(n)` puts an `httpcall.Limiter` on the run: it counts every call of the execution, whichever node or nested body sends it. The call past `n` is not sent and not recorded; `httpcall.Start` returns a `spi.UserError` with code `HTTP_CALL_LIMIT_EXCEEDED` and the node fails. Zero or less never refuses, which is what a control plane that does not send the field gets.

The limit reaches the runner as `max_http_calls_per_execution` on a self-hosted claim (`controlplane.ClaimedJob`), a one-shot `jobrunner.Job` and an ephemeral `Package`.

## Response size

A request node reads at most 10 MiB of response body (`node.DefaultMaxResponseBytes`). A larger body is not kept: the node fails with `RESPONSE_TOO_LARGE`, naming the host and the limit. A `Content-Length` above the limit fails before the body is read; otherwise the read stops one byte past the limit. `runner.WithMaxResponseBytes(n)` changes the limit for a run; the self-hosted runner and ephemeral mode read it from `ECHOPOINT_MAX_RESPONSE_BYTES` (bytes, default 10485760).

Assertions and outputs evaluate against the whole body, but a request result reports at most 1 MiB of it (`node.ReportedResponseBodyBytes`). Past that, `response_body` holds the first 1 MiB, `response_body_parsed` is left out and `response_body_truncated` is `true`, in progress events and the completion alike. The full size remains in the call's `response_bytes`. Secret masking runs on the reported body, so only a secret cut by the 1 MiB boundary can leave its first characters unmasked.

## Response memory

A request node holds only what its assertions and outputs need, and only while they run:

- A node whose assertions and outputs use only `status_code` and `header` extractors keeps the first 1 MiB of the body, the part its result reports, and counts the rest without storing it. The size limit still applies to the whole body.
- Any other extractor reads the body, so the node keeps all of it. A body above 1 MiB is parsed (JSON tree or text) only when an extractor first asks for it; a smaller one is parsed at once, because its result reports the parsed form.
- Once the engine has run the node's assertions, outputs and secret-output learning, it releases the response ([`ResponseReleaser`](../../pkg/node/assertion_eval.go)). Each attempt of a retried node releases its own. From then on the result keeps only its reported body, so a finished node holds at most 1 MiB until the flow ends.

### Buffered response budget

A response budget ([`node.ResponseBudget`](../../pkg/node/response_budget.go)) bounds the bodies held at once by every request node of every flow sharing it, so parallel nodes and parallel flows cannot multiply memory without bound. Before reading a body, a node reserves two budget bytes per byte it keeps: one for the bytes, one for the parsed form built from them. It holds the reservation until its response is released. A body with `Content-Length` reserves it at once; one without reserves 64 KiB, then, if it is longer, what the node may keep, and gives back the unused part when the read ends. A body costing more than the whole budget waits for all of it and is read alone.

A node that cannot reserve waits. The wait counts against the node's own request timeout; when the timeout elapses first, the node fails with `REQUEST_TIMEOUT` ("timed out waiting for runner memory to read its response"). The budget counts response bodies only: outputs extracted from a body, reported results and progress events add to it.

| Runner | Budget |
| --- | --- |
| Self-hosted (`serve`) | `ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES` (bytes, default 134217728, 128 MiB), shared by all `ECHOPOINT_MAX_PARALLEL_FLOWS` jobs |
| Ephemeral mode | `ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES`, same default, for its one execution |
| One-shot job runner (`pkg/jobrunner`) | 128 MiB (`config.DefaultMaxBufferedResponseBytes`) |
| Library callers of `runner.Run` | none unless `runner.WithResponseBudget` passes one |

The default holds six fully read 10 MiB bodies, or 64 responses whose nodes only check status and headers. Go's collector lets the heap grow to about twice its live size, so a runner that only reads large responses peaks near twice the budget plus its own working set. Give a container at least four times the budget, or lower the budget for smaller containers.

`BenchmarkConcurrentLargeResponses` in [`internal/runtime`](../../internal/runtime/response_memory_test.go) measures this end to end (3 flows of 4 parallel 10 MiB GETs through the runtime, redaction and progress reporting), and `TestConcurrentLargeResponsesStayWithinTheMemoryTarget` keeps the peak heap under 300 MiB.

## Compatibility

Echopoint decodes node results into typed structs with `encoding/json`, so a control plane that does not know `http_calls` ignores it.

## Self-hosted request pacing

Set `ECHOPOINT_MS_BETWEEN_REQUESTS` to a non-negative integer in milliseconds
(for example, `100`) to space outbound flow request starts in a self-hosted
runner. Unset or `0` disables pacing. One pacer is shared by every concurrent
job in the process, including request/SSE nodes, redirects, retries and nested
flows. Separate runner replicas have independent pacers. The first request is
immediate; an idle runner does not accumulate burst capacity.

Waiting honors the request's cancellation and deadline. Calls are recorded only
after pacing, so queue time is included in node duration but not HTTP call
duration. Control-plane polling, heartbeats, progress, completion and webhook
reads are unaffected. This setting applies to the self-hosted runtime; embedded
library consumers keep their existing behavior.
