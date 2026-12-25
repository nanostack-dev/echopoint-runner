# Browser node

A `browser` node (`spi.KindBrowser`, [`pkg/node/browser_node.go`](../../pkg/node/browser_node.go)) runs steps in Chromium on a self-hosted runner: open a page, fill a form, click, check what a person sees, read a value for the next node. It runs only where the runner's operator opted in.

[saltimbanque](https://github.com/nanostack-dev/saltimbanque) drives the browser and owns the step format: how a target is found, how long a step waits, what each verb accepts ([steps](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md)). This page covers what the runner adds.

## Turn it on

| Variable | Default | Meaning |
| --- | --- | --- |
| `ECHOPOINT_BROWSER_ENABLED` | `false` | Runs browser nodes and declares the capability `browser_node` on every claim. |
| `ECHOPOINT_BROWSER_PATH` | empty | The Chromium to start. Empty takes `SALTIMBANQUE_CHROMIUM`, then the build that `saltimbanque install` downloaded, then an installed Chromium or Chrome. |
| `ECHOPOINT_BROWSER_MAX_CONCURRENT` | `2` | Browsers at once. More browser nodes wait for a free place. |
| `ECHOPOINT_BROWSER_NETWORK` | `private` | `private`: pages may open private and loopback addresses, as request nodes do. `public`: only the public internet. |
| `ECHOPOINT_BROWSER_SANDBOX` | `false` | Chromium's own sandbox. Docker's default seccomp profile refuses it. |

[`Dockerfile.browser`](../../Dockerfile.browser) is the runner with the Chromium build that this version of saltimbanque was tested with, pushed as `main-<sha>-browser` beside the plain image. It enables browser nodes itself.

Run it as its own service with a runner label, not in place of the runner that takes every flow: a heavy page needs about 1 GB, and a browser that uses up the memory of a container must not end unrelated runs. Give it an init process (`docker run --init`, `init: true`), which reaps the processes that Chromium leaves behind.

At startup the runner starts a browser and closes it ([`node.NewBrowserHost`](../../pkg/node/browser_host.go)). If that fails, the runner exits instead of declaring a capability it does not have: every job routed to it would fail.

Without its own sandbox, which is the default, Chromium runs as the user of the runner with nothing between them. A page that uses a hole in Chromium can then read what that user can read: the runner's API key in its `.env` file, and other open browsers. Turn on `ECHOPOINT_BROWSER_SANDBOX` where the host allows it, keep the runner up to date, since it brings the Chromium build, and open pages that you trust.

Two gates keep a browser off every other runner, as for the [bash node](bash-node.md#bash-opt-in): Echopoint hands a job with a browser node only to a claim that declares `browser_node`, and a runner without the option fails the node with `BROWSER_NOT_ENABLED`. `controlplane.Capabilities()` never lists it. A library caller passes `runner.WithBrowsers(host)`, or sets `jobrunner.Config.Browsers` and adds `jobrunner.CapabilityBrowserNode` to its claim. On a Cloud job the node always fails with `BROWSER_NEEDS_SELF_HOSTED_RUNNER`.

## Data

| Field | Meaning |
| --- | --- |
| `steps` | Required, 1 to 200 [steps](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md). A key that no step has is refused, never ignored. At most 7 of them are `screenshot` steps, and all together take at most 1 MiB as YAML, the limit of a flow file. |
| `base_url` | Where relative addresses start. A template. |
| `viewport`, `locale`, `timezone` | For example `1280x720`, `fr-CA`, `Europe/Paris`. |
| `files` | Files for `upload` steps, at most 10, each `{filename, content, content_type, encoding}` with at most 1 MiB of `content`. `encoding` is `text` (default, a template) or `base64`. |
| `timeout_ms` | Limit of all steps. Default 120000, allowed 1 to 600000. |

Texts of steps are templates. `{{name}}` is a value of the flow, resolved once before the first step; `{{steps.name}}` is a value that an earlier `read` step saved, so a node with the ID `steps` cannot be referenced here. A name without a value fails the node before the first step.

An upload never reads a file of the runner's host: `files` in a step names an entry of the node's `files`, and a path is refused.

## Execution

- Each node starts its own Chromium with a new profile and ends it, so nothing passes from one run to the next. Chromium gets none of the runner's environment, which holds `ECHOPOINT_RUNNER_API_KEY`.
- Steps run in order and the first failure ends the node. A step is never retried: a click may have changed something. saltimbanque waits for elements by itself.
- Every connection goes through [`BrowserHost.dial`](../../pkg/node/browser_host.go): pages, redirects, iframes, scripts and WebSockets. The address is checked after name resolution, so a public name that leads to a refused address is refused too. Link-local addresses and cloud metadata services are refused under both policies. On a [tailnet](tailnet.md), pages reach the same hosts as request nodes.
- `file:`, `chrome:` and other local addresses are refused.
- Page traffic does not count against the HTTP call limit, is not paced and is not in `http_calls`: one page can send a hundred requests. Connections are in the debug log.

## Result

The outputs, published for `{{node_id.title}}`-style references, and the body that assertions read:

```json
{"values": {"order": "A-1042"}, "final_url": "https://shop.example/paid", "title": "Paid", "duration_ms": 3120}
```

`values` holds what `read` steps saved, by `save_as`: `{{node_id.values.order}}`. They have at most 1 MiB together. A request node reports as much of a response body ([response size](http-calls.md#response-size)), and the values travel like it: in the event of the node and in the completion of the run. A body is cut there, but the next node reads the values, and half a value would be a wrong one. So over the limit the node fails with `BROWSER_VALUES_TOO_LARGE` and keeps none.

The page writes `title` and `final_url`, so they are cut: the title to 2048 characters, before it leaves the page, and the address to 2 KiB. A cut text ends with `…`, and assertions see the cut text too.

The result also has:

- `steps`: each step with its target, status (`passed`, `failed`, `skipped`, `not_run`), time, error and warnings. It names what was filled, never the value.
- `screenshots`: at most 8, from at most 7 `screenshot` steps and one named `failure` when a step fails. They are JPEG, at most 256 KiB each and 1 MiB together. One that stays larger is reported with `omitted: "too_large"` and no data, never cut. The picture of the failure is never left out for its size: it may take the whole 1 MiB, and is made smaller until it fits. `omitted: "may_show_secret"` is explained under [Secrecy](#secrecy).
- `pages` that opened, `dialogs` that no step expected, `downloads` (name, address and size; the content is not kept, and a file over 64 MiB fails the step), and `browser_version`.

A failed node keeps its outputs, so an always-run node can read them.

Only a browser node at the top of a flow has steps and pictures in the report. The result of a loop, a poll or a module holds iterations, attempts or outputs, not the results of the nodes inside, so a browser node there leaves no picture, also not of its failure. To see the page of a failure, run the node at the top of a flow.

## Errors

All are `spi.UserError`s.

| Code | When |
| --- | --- |
| `BROWSER_NOT_ENABLED` | The operator did not enable browser nodes, or a library caller did not pass `runner.WithBrowsers`. |
| `BROWSER_NEEDS_SELF_HOSTED_RUNNER` | The node ran on a Cloud job. |
| `BROWSER_EXPECTATION_FAILED` | An `expect` step did not see what it wants. The message has what the page showed. |
| `BROWSER_STEP_FAILED` | Another step failed: no such element, several matches, covered, a page that did not load. |
| `BROWSER_TIMEOUT` | `timeout_ms` of the node ended. |
| `BROWSER_ADDRESS_REFUSED` | A step led to an address that the policy refuses. |
| `BROWSER_CRASHED` | The page or the browser crashed, most often for lack of memory. |
| `BROWSER_START_FAILED` | Chromium did not start. |
| `BROWSER_CANCELLED` | The run was cancelled. |
| `BROWSER_VALUES_TOO_LARGE` | The `read` steps saved more than 1 MiB together. |
| `BROWSER_INPUT_INVALID` | A value made a step invalid, such as an address that is not http or https. |
| `NODE_INPUT_VALIDATION_FAILED` | A template names an input or output that has no value. |

## Secrecy

The page gets every value that the run's [redaction](secret-redaction.md) masks before the first step, and each one that a parallel node learns later, at once ([`redact.Watch`](../../pkg/redact/context.go)). Pictures cover each text of the page that shows one, whether or not a step names it, and the field it was typed into. A picture that was taken before a parallel node learned a secret can show it.

- **`read` with `secret: true`** makes its value a secret output of the run: masked from then on, while later nodes still read it. A picture from before that step can show the value, so it has no data and `omitted: "may_show_secret"`. Read a secret as soon as the page shows it: when an earlier step fails, nobody knows the secret yet, and the picture and the error can show it.
- **A declared output with `secret: true`** can come from any part of the page, so its node keeps no picture. Its value is masked in all texts, also when the node fails after the read. When a step fails before the value was read, the report is sealed (below). To keep the steps and the covered pictures, use `secret: true` on the `read` step and `{{node_id.values.name}}` in the next node instead.
- **A secret too short to mask by value** is masked by name only. When a step or a file names one (`{{mint.pin}}`), or when the node reads one itself, the report is [sealed](secret-redaction.md#learned-values) like that of the node that produced it: no steps, no pictures, and `values`, `title`, `final_url` and the outputs that the node declares masked by name. If a step also failed, the error has the code and the step, not the reason, which could quote the page. For a `read` with `secret: true` the reason stays, because saltimbanque masks the value there. The message of a failed assertion leaves out the values it compared.

A text that is cut loses the first part of a secret at the cut too ([`redact.HideCut`](../../pkg/redact/context.go)), because masking by value would not find it.

Pixels are not searched: a secret that a page draws in a canvas, an image or a video shows in a screenshot, and so does one of fewer than four characters outside a field. A short secret output that the page shows although no step names it is not found either. Pictures cover up to about 4 MiB of secrets; a run with more fails its `screenshot` steps.

## Flow files

The flow file writes the node as `browser:` ([flow files](flow-files.md#browser-steps)).

## Tests

[`browser_host_test.go`](../../pkg/node/browser_host_test.go) covers the address policy, the tailnet and the limits of screenshots; [`browser_node_test.go`](../../pkg/node/browser_node_test.go) validation, a full run, failures, the limits of texts and values, the time limit and a cancel; [`pkg/runner/browser_test.go`](../../pkg/runner/browser_test.go) that no secret is reported; [`browser_secrecy_test.go`](../../pkg/runner/browser_secrecy_test.go) the rules under Secrecy, by the colors in the pictures; [`pkg/flowdsl/browser_test.go`](../../pkg/flowdsl/browser_test.go) the flow file.
