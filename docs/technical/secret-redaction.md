# Secret redaction

The runner masks secret values in everything it reports: node results, the flow result, `node.finished` and `flow.finished` progress events, and returned errors. The engine itself keeps working with the real values, so downstream nodes still send them. Masking happens once, at the [`runner.Run`](../../pkg/runner/runner.go) boundary, through [`pkg/redact`](../../pkg/redact/redact.go). A node result is masked once per set of secret values: its `node.finished` event, the `flow.finished` event and the returned result share that masked copy, and a value learned in between masks the result again.

## What is secret

| Source | Declared by | Masked from |
| --- | --- | --- |
| Secret input | `secret_input_keys` on the job, ephemeral package or referenced flow (`runner.WithSecretInputKeys`) | the start of the run |
| Replaced secret | a secret of the claim that the caller of `jobrunner` gave another value for ([`Job.ReplaceInputs`](../../pkg/jobrunner/replace_inputs.go), `runner.WithSecretTexts`) | the start of the run |
| Secret output | `"secret": true` on a node output | the moment the node extracts it |
| Password of a browser node's `http_credentials` | nobody: it is always one ([browser node](browser-node.md#secrecy)) | the start of that node |

```json
{"name": "jwt", "secret": true, "extractor": {"type": "json_path", "path": "$.jwt"}}
```

Redaction works by value, not by field. Every string in a report that contains a secret value has that value replaced by `***`, and so does every JSON number equal to a secret output value, including a base64 `response_body` (decoded, masked and re-encoded). The escaped forms of the value are replaced too: its HTML form, its JSON-escaped forms, and every form a URL writes it in ([`writtenForms`](../../pkg/redact/forms.go)). A request node percent-encodes `query_params` into `request_url`, as `url.Values.Encode` does (`a b&c` becomes `a+b%26c`), and Go escapes a URL path (`a%20b`); a secret in either is reported as `***`. So is one that was escaped more than once: a redirect to a sign-in page carries the first URL inside its own query (`/login?next=…`), where `/` is `%252F`. Which signs are escaped and the case of the hex digits do not matter. An escaped letter or digit is not looked for, because neither Go nor browsers write one.

A text is read once, however many secrets the run has: `BenchmarkText` in [`pkg/redact`](../../pkg/redact/redact_bench_test.go) masks 5 MB with 1, 50 and 500 of them. Secrets that overlap in a text are masked as one. A text in which a long secret nearly repeats at every byte, such as a page of one letter and a secret of thousands of that letter, would take time by the length of both: from the place where it has taken too long, the rest of such a text is replaced by one `***`, and a downloaded file like it is not kept. As a result:

- A secret output is masked in the response that produced it, in its node's `outputs`, in `final_outputs`, in the `inputs` and request headers of every node that references it, and in errors.
- A module output bound to a child's secret output (`output_bindings: {"token": "mint.jwt"}`) is masked in the module result, its `child_final_outputs` and its consumers, without its own flag: it carries the same value.
- A map or array output marks each of its leaves secret.
- A number or boolean output is masked like a string of the same text. `{"num": 123456}` is reported as `{"num": "***"}` in its node's outputs, its consumers' inputs and a typed request body that embeds it (`{"typed": "{{{mint.num}}}"}`); a short one such as `true` is withheld (below).

## Capability declaration

A runner older than secret output support ignores the flag and reports the value in clear. So every self-hosted claim (`POST /runner/jobs/next`) declares `"capabilities": ["secret_outputs"]` ([`controlplane.Capabilities`](../../internal/controlplane/client.go)). A caller that claims a job itself, such as the CLI's ephemeral run, declares [`jobrunner.Capabilities()`](../../pkg/jobrunner/capabilities.go). The control plane fails a job whose flow or referenced flows declare a secret output when its claim lacks the capability (Echopoint ADR-0019).

## Learned values

A secret output's value is learned leaf by leaf, a number or boolean in the text JSON writes it in (`12345678`, `true`). A leaf of at least 6 characters (`redact.MinLearnedLength`) is masked by value, up to 500 distinct values per run (`redact.MaxLearnedValues`); a value learned twice counts once. Any other leaf is too short to mask by value without masking that text everywhere in the run, or would pass the cap, so the output is **withheld** instead. This fails closed:

- The output is masked by name: in its node's `outputs`, in `final_outputs` (`mint.pin`), in the `inputs` of every node that references it (`mint.pin`, `mint.pin.0`), in a module's `child_final_outputs`, and in a module output bound to it.
- The other outputs of its node that carry what the node read are masked in the node's `outputs` and in `final_outputs`: the message of an email wait, the tests of a run tests node, and what a database or bash node returned ([`sealedOutputs`](../../pkg/redact/redact.go)).
- The node that extracted it is reported with only the fields that cannot carry it: `node_id`, `display_name`, `node_type`, `run_when`, `inputs`, `outputs`, `error_code`, `error_message`, `skip_reason`, `missing_inputs`, `executed_at`, `duration_ms`, `response_status_code`, `http_calls` and `assertion_results` with `actual`, `expected` and `error` masked. Its request, response and child detail are dropped. When one of its assertions fails, the message has the position, the extractor and the operator, not the values ([`withoutWithheldValues`](../../pkg/engine/execution.go)).

A body flagged secret therefore masks its long leaves wherever they appear, keeps short text such as `ok` or `true` readable in other nodes, and drops the response that produced it.

The engine adds a secret output's value before it reports the node that extracted it ([`learnSecretOutputs`](../../pkg/engine/execution.go)). The run's redactor travels in the node context, so module, loop and poll bodies add to the same set. A node that fails before reporting a secret output, because another output or an assertion template erred, still has the value extracted from its response and added. Every attempt learns its secret outputs before the engine releases its response (see [response memory](http-calls.md#response-memory)).

## Logs

Log lines are written outside the reporting boundary, so no producer logs a resolved value. A node failure message can still quote one: a failed assertion reports `expected=… actual=…`. The engine's `Node execution failed` line, the loop's `Loop iteration failed; continuing` line and the poll's `Poll body execution failed` and `Poll exit condition not yet met` lines therefore mask that message through the run's redactor with [`redact.ErrorMessage`](../../pkg/redact/context.go), which the node context carries. A value masked by name only, rather than by value, is not masked in logs.

## Limitations

- Masking matches text. A short secret input such as `1` masks every occurrence of that text in the run's reports. A withheld secret output is masked only by name, so a consumer that embeds it in its request URL, headers or body, or a response that echoes it, still reports it. Only flag outputs that hold credentials or tokens. The fields the runner writes itself (`node_id`, `node_type`, `run_when`, `error_code`, `executed_at`, and the numbers `duration_ms`, `response_status_code`, `attempts`, `iterations`, `event_count`, `delay_ms` and those of `http_calls`, and in a [browser node](browser-node.md) the positions, sizes, `verb`, `status` and bytes of its lists) are never masked, so the report still decodes. A secret found only in the base64 text of a `response_body`, not in its bytes, replaces the whole body.
- Inside JSON structures a number is masked only when it equals a secret output value masked by value. A numeric secret input is masked in text such as a body or an error, but not as a JSON number. An object or array secret input is masked as its whole JSON text, and each of its values of at least 6 characters is masked on its own; a shorter one stays readable where it is reported apart from the whole.
- Only the value's exact text, the same text with each run of spaces and line breaks as one space (from 6 characters on), and its HTML, JSON and URL-escaped forms are matched. A server that echoes it base64-encoded or split, such as a JWT's segments, is not caught. The escaped forms of a short secret input over-mask like its text does: `a b` also masks `a+b` and `a%20b`.
- A value is masked from the moment it becomes secret. A secret output value that already appeared in an earlier report, for example one a server returned before the flow extracted it, is not masked retroactively.
- Results that were stored before a value was declared secret keep the value. Removing it means purging those results in the control plane, and the credential should be rotated.

Tests: [`pkg/redact`](../../pkg/redact/redact_test.go), [secret input redaction](../../pkg/runner/redaction_test.go), [secret output redaction](../../pkg/runner/secret_output_test.go) and [log redaction](../../pkg/runner/log_redaction_test.go).

A bash node cuts its stdout and stderr at 64 KiB before a secret that straddles the cut ([`redact.SafeCut`](../../pkg/redact/context.go)), so no part of it is left for masking to miss; see [bash node](bash-node.md#secrecy).

A browser node gives the page all secrets of the run, also those that another node learns meanwhile ([`redact.Watch`](../../pkg/redact/context.go)), and screenshots cover them. A video cannot, so a run that knows a secret has none ([`redact.HasSecrets`](../../pkg/redact/context.go)) unless its author allows it. A file that a page downloaded is given to others as it is, so it is searched instead, and kept only when it is plain text without a secret ([`redact.MayHold`](../../pkg/redact/file.go)); see [downloads](browser-node.md#downloads). A browser node that uses a withheld value is sealed too ([`redact.Seal`](../../pkg/redact/context.go)), because the page can show it anywhere; see [browser node](browser-node.md#secrecy).

Database nodes sanitize the connection URL and its password out of every error text they write, because a driver error repeats the URL; see [database nodes](database-nodes.md#secrecy).
