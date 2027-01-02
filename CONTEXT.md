# Domain context

| Term | Meaning in this repository |
| --- | --- |
| Flow | Directed graph of nodes, edges, inputs, assertions and final outputs executed by the engine. |
| Execution | One run of a flow with its own scheduling state and result. |
| Node | A typed operation; node `data` JSON uses the contract's snake_case field names. |
| Template reference | `{{ref}}` or `{{{ref}}}` in node data naming a flow input or `node_id.output`, optionally followed by a path such as `.0.id` into its value; see [template references](docs/technical/template-references.md). |
| Loop item | The element of a loop's `items` array injected into its body as the flow input `item` (or `item_var`) for one iteration. |
| Output view | Read-only snapshot of committed outputs taken when a node starts. |
| Control plane | Echopoint API owning jobs, authentication, tenant policy and accepted progress/SSE contracts. |
| Self-hosted runner | Long-lived process which claims jobs and reports progress/completion to the control plane. |
| Tailnet device | The self-hosted runner's identity in the operator's Tailscale tailnet: registered once, kept in `ECHOPOINT_TAILSCALE_STATE_DIR` and reused on every start. Flow step targets dial through it; control-plane calls do not. See [tailnet](docs/technical/tailnet.md). |
| Ephemeral runner | Short-lived execution initiated by a caller with flow-level authentication; it does not claim queued jobs. |
| Unrecorded run | A run that Echopoint deletes when it ends. Its result, pictures and videos stay with the Ephemeral runner. See [unrecorded jobs](docs/technical/unrecorded-jobs.md). |
| Observer | Receives execution progress without becoming a control-flow decision hook. |
| User error | Flow-author error represented by `spi.UserError`; the engine reports it at debug rather than as a runner fault. |
| Secret input | A flow input named in `secret_input_keys`; its value is replaced by `***` in every result, progress event and error the run reports. See [secret redaction](docs/technical/secret-redaction.md). |
| Secret output | A node output declared with `"secret": true`; from the moment the node extracts it, its value is masked like a secret input wherever it appears, including module outputs and downstream inputs that carry it. |
| HTTP call | One outbound HTTP request a node sent during an execution; each loop iteration, poll attempt, retry and SSE reconnect is its own call. Control-plane reads such as webhook-wait polling are not HTTP calls. A top-level node's result lists its calls, its bodies' included, in `http_calls`. |
| Run inbox | The email address the control plane creates for one run that contains an `email_wait`, injected as `inbox.address` with `inbox.local`, `inbox.domain` and `inbox.messages_url`. It expires 120 minutes after launch. See [email wait](docs/technical/email-wait.md). |
| Email wait | An `email_wait` node: it reads the run inbox with the job token until a message matches, and outputs its parts, its `links` and its `code`. Inbox reads are control-plane reads, not HTTP calls. |
| Database step | A `postgres` or `redis` node: one statement or command on a customer's private PostgreSQL, Redis or Valkey, run only on a self-hosted runner or the CLI. Its `url` names a secret flow input and `writes_allowed` comes from the connection. See [database nodes](docs/technical/database-nodes.md). |
| Postgres node | A `postgres` node (`spi.KindPostgres`): one SQL statement with `$n` placeholders and bound `params`; outputs `rows_affected` and `rows` (at most 100). |
| Redis node | A `redis` node (`spi.KindRedis`): one command and its `args` on Redis or Valkey; output `reply`. Dangerous commands are refused at decode. |
| Bash node | A `bash` node (`spi.KindBash`): one `bash -c` command on a self-hosted runner's host, with only `PATH`, `HOME`, `LANG` and its `env`; outputs `exit_code`, `stdout`, `stderr` (each at most 64 KiB), `stdout_truncated`, `stderr_truncated` and `duration_ms`. Its `command` is not a template. See [bash node](docs/technical/bash-node.md). |
| Bash opt-in | The runner operator's consent to run bash nodes: `ECHOPOINT_BASH_ENABLED=true`, passed to runs as `runner.WithBashEnabled` and declared on claims as the capability `bash_node`. Off by default, and off for every library consumer that does not pass the option. |
| Browser node | A `browser` node (`spi.KindBrowser`): steps in Chromium on a self-hosted runner, or in a Cloud job with a browser for public addresses, driven by [saltimbanque](https://github.com/nanostack-dev/saltimbanque), which owns the step format; outputs `values` (what `read` steps saved), `final_url`, `title` and `duration_ms`. See [browser node](docs/technical/browser-node.md). |
| Browser opt-in | The runner operator's consent to run browser nodes: `ECHOPOINT_BROWSER_ENABLED=true`, passed to runs as `runner.WithBrowsers` and declared on claims as the capability `browser_node`. Off by default. |
| Browser video | The recording of a browser node with `video`: an mp4 or a gif that the runner uploads apart from the result, which has only its size and length, or why there is none (`omitted`). A run that knows a secret has none unless the author sets `with_secrets`. See [video](docs/technical/browser-node.md#video). |
| Kept download | A file that a page downloaded and that the runner uploads apart from the result, which has its name and size and `kept`, or why nobody can open it (`omitted`). In a run that knows a secret, only a plain text file without it is kept, unless the author sets `keep_downloads: all`. |
| Browser session | The cookies and the local storage of a browser, which a browser node with `keep_session` publishes as the secret output `session`, and with which another one starts (`session`), signed in as the same person. See [session](docs/technical/browser-node.md#session). |
| Page error | An error of a page that no script has caught, or a rejected promise that nobody handles. With `fail_on_page_errors` it fails the step of the browser node that runs then (`BROWSER_PAGE_ERROR`) unless `allow` names it, and the result lists it in `page_errors`. See [errors of the page](docs/technical/browser-node.md#errors-of-the-page). |
| Run tests node | A `run_tests` node (`spi.KindRunTests`): Echopoint runs test flows, each as a run of its own, and the node waits for their verdict; outputs `total`, `passed`, `failed` and `tests`. Only an automation has one, at its top level. See [run tests node](docs/technical/run-tests-node.md). |
| Automation | A flow with `role: automation`: it does work, such as a deploy, so no tag picks it and no module calls it. The other roles are `test`, the default, and `function`. |
| Input node | An `input` node (`spi.KindInput`): declares a function flow's JSON Schema input properties (`type`, `format`, `enum`, `default`, `required`, `secret`), validates caller-supplied `FlowInputs`, and exposes them as `{{input.<name>}}`. Rejected at parse time unless `ParseOptions.AllowInputNodes` is true. |
| Output node | An `output` node (`spi.KindOutput`): resolves and validates a function flow's declared JSON Schema return fields (`value`, `type`, `format`, `enum`, `secret`), propagating secret redaction and auto-exporting to parent `module` calls when `output_bindings` is omitted. Rejected at parse time unless `ParseOptions.AllowOutputNodes` is true. |
| HTTP call limit | The most HTTP calls one execution may send (`max_http_calls_per_execution`). The node whose call would pass it fails with `HTTP_CALL_LIMIT_EXCEEDED`. |
| Response budget | The response body bytes, with their parsed form, that every request node sharing a runner may hold at once (`ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES`). A node that cannot reserve its body waits within its request timeout. |
| Flow file | A YAML file holding one flow, which `pkg/flowdsl` compiles to the create-flow request and decompiles back. It keeps an absent `description` or `tags` key apart from one written empty, so an update can clear them. See [flow files](docs/technical/flow-files.md). |
| Transient control-plane error | A 5xx, 429 or edge 404 answer (a 404 whose body has no API error code), a network error, an EOF or a single-attempt timeout from the control plane (`controlplane.IsTransient`). Completion and the final event flush retry it with capped backoff inside a 60 s budget; any other answer stops them at once, including a 404 with a code such as `RUNNER_JOB_NOT_FOUND`. |

The [architecture](docs/technical/architecture.md) identifies current implementation packages.
