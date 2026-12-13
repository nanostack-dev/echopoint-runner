# Bash node

A `bash` node (`spi.KindBash`, [`pkg/node/bash_node.go`](../../pkg/node/bash_node.go)) runs one shell command on the host of a self-hosted runner and reports its exit code, stdout and stderr. A flow uses it to seed or inspect something only that host can reach, such as a script, a CLI or a local file. It runs only where the runner's operator opted in.

## Bash opt-in

A bash node runs a command chosen by whoever edits the flow, with the runner's user and network. Two gates keep it off every runner that did not ask for it:

1. **The operator opts in on the runner.** `ECHOPOINT_BASH_ENABLED=true` ([`config.Load`](../../internal/config/config.go), default `false`; `true`, `1`, `false` and `0` are the accepted forms) makes the runtime pass [`runner.WithBashEnabled(true)`](../../pkg/runner/runner.go) to each run, and every self-hosted claim then declares the capability `bash_node` ([`controlplane.CapabilityBashNode`](../../internal/controlplane/client.go)). Without it, a bash node fails with `BASH_NOT_ENABLED` before anything starts. `controlplane.Capabilities()` and `jobrunner.Capabilities()` never list `bash_node`: they describe the build, and the CLI's ephemeral claim declares them.
2. **The control plane routes.** Echopoint refuses to hand a job containing a bash node to a claim without `bash_node`, and runner labels ([architecture](architecture.md#runner-labels)) let an organization send bash flows only to the runners meant for them. Echopoint implements this rule; the runner trusts it but still refuses on its own when not enabled.

Library consumers (the Echopoint cloud worker, the CLI's embedded and ephemeral runner, [`pkg/jobrunner`](../../pkg/jobrunner/jobrunner.go)) leave bash disabled: `runner.Run` runs no bash command unless the caller passes `runner.WithBashEnabled(true)`, and a `pkg/jobrunner` caller sets `jobrunner.Config.BashEnabled` and adds `jobrunner.CapabilityBashNode` to its own claim.

A bash node also refuses to run on a Cloud job (`CLOUD_JOB_ID` set, [`clouddial.Job`](../../pkg/clouddial/dial.go)) with `BASH_NEEDS_SELF_HOSTED_RUNNER`, whatever the option says.

The API value `bash_node` entered Echopoint's `RunnerCapability` enum in nanostack-dev/echopoint#1183. A runner that declares a capability the prod API does not know has every claim refused with 400, so the [contract test](../development/testing.md) validates a claim with bash enabled too.

## Data

| Field | Meaning |
| --- | --- |
| `command` | Required, not blank, at most 64 KiB. Runs as `bash -c <command>`. Not a template: a command containing `{{` is rejected when the flow is decoded, so a step output can never become shell syntax. Pass values in `env` and read them as `"$NAME"`. A command that needs a literal `{{` splits it with shell quoting: `docker ps --format '{''{.Names}}'`. |
| `env` | Optional map, at most 32 entries. Keys match `^[A-Z_][A-Z0-9_]*$`. Values are templates resolved like any other node field; a value that resolves to a non-string (a number, an object) is passed as its JSON text. A NUL byte fails the step. |
| `timeout_ms` | Default 60000, allowed 1 to 600000. |

`env` refuses keys the runner sets itself (`PATH`, `HOME`, `LANG`) and keys that change how bash starts or what the dynamic loader injects (`BASH_ENV`, `ENV`, `SHELLOPTS`, `BASHOPTS`, `IFS`, `PS4`, `LD_*`, `DYLD_*`): a step output resolved into one of them would run code the command never named.

## Execution

- bash is found with `exec.LookPath("bash")` on the runner's `PATH`. The runner's [Docker image](../../Dockerfile) installs it; on another host the operator installs it.
- The command runs in its own process group. When bash exits, the timeout elapses or the run is cancelled, the runner sends `SIGKILL` to the whole group, so a background child (`sleep 300 &`) does not outlive the step. A process that leaves the group (`setsid`) is not killed; its hold on stdout or stderr is cut 2 s after bash exits.
- The working directory is a fresh temporary directory, removed after the step.
- The environment is only `PATH` (the runner's), `HOME` (the temporary directory), `LANG=C.UTF-8` and the node's `env`. The runner's own environment, which holds `ECHOPOINT_RUNNER_API_KEY` and other secrets, is never inherited. bash adds `PWD`, `SHLVL` and `_` itself.
- stdin is empty (`/dev/null`).
- The command is never retried: the node retries nothing, and the opt-in `runner.Retry` middleware must not be installed for flows with bash steps.
- Process groups need Linux or macOS. On other platforms the node fails with `BASH_START_FAILED`.

## Result

The node outputs, published for `{{node_id.stdout}}`-style references, and the assertion body hold:

```json
{"exit_code": 0, "stdout": "done\n", "stderr": "", "stdout_truncated": false, "stderr_truncated": false, "duration_ms": 41}
```

`$.exit_code` and `$.stdout` JSONPath assertions and outputs work as on a request response body. The result also reports `command`. Each stream keeps its first 64 KiB; `stdout_truncated` or `stderr_truncated` is true when the stream was longer. The runner reads the rest and discards it, so a chatty command never blocks on a full pipe. `exit_code` is `-1` when bash was killed by a signal (a timeout or a cancel).

A failed command keeps its outputs (as a request node does after an assertion failure), so an always-run node can read `{{node_id.stdout}}` and `{{node_id.exit_code}}` of a failed step.

## Errors

All are `spi.UserError`s.

| Code | When |
| --- | --- |
| `BASH_NOT_ENABLED` | The runner's operator did not enable bash (`ECHOPOINT_BASH_ENABLED`), or a library caller did not pass `runner.WithBashEnabled(true)`. |
| `BASH_NEEDS_SELF_HOSTED_RUNNER` | The node ran on a Cloud job. |
| `BASH_EXIT_NONZERO` | The command exited with a nonzero status: `command exited with status N`. Outputs are kept. |
| `BASH_TIMEOUT` | `timeout_ms` elapsed; the process group was killed. Outputs are kept. |
| `BASH_CANCELLED` | The run was cancelled (a rejected lease or a shutdown); the process group was killed. Outputs are kept. |
| `BASH_START_FAILED` | bash was not found, the working directory or a pipe could not be created, bash could not start, or the platform is not Linux or macOS. |
| `BASH_INPUT_INVALID` | A node built outside the decoder failed validation, or an `env` value failed to resolve or held a NUL byte. |
| `NODE_INPUT_VALIDATION_FAILED` | An `env` template names an input or output that has no value. |

## Secrecy

A secret input or secret output passed through `env` is masked as `***` wherever the run reports it: `stdout`, `stderr`, the node's `inputs` and `outputs`, downstream nodes, events and errors, by the run's [secret redaction](secret-redaction.md). The engine keeps the real text: an assertion, an extracted output and a downstream `{{node_id.stdout}}` see what the command printed.

A secret cut in two at 64 KiB would leave its first part readable, because masking matches the whole value. So the cut moves back to where a secret that straddles it starts ([`redact.SafeCut`](../../pkg/redact/context.go)), and the stream is reported as truncated. The runner reads 4 KiB past the cut to find such a secret; a secret longer than that which starts within its last bytes is a known limit. When a secret output of the bash node itself is withheld (too short to mask by value), its `stdout` and `stderr` are masked by name, as a database node's returned data is.

The redaction matches text: a command that prints a secret transformed (base64, reversed, split) is not caught. Treat a bash step as able to read every value its `env` names.

## Flow files

The flow file writes the node as `bash:` with `command`, `env` and `timeout_ms` ([flow files](flow-files.md#bash-steps)).

## Tests

[`pkg/node/bash_node_test.go`](../../pkg/node/bash_node_test.go) covers validation, exit 0, a nonzero exit, a timeout and a cancel that kill the process group, a background child killed after exit, the environment not inherited, truncation, the disabled and Cloud refusals and env resolution. [`pkg/runner/bash_test.go`](../../pkg/runner/bash_test.go) covers secret masking through `env` while downstream nodes read the real text, the truncation boundary, sealed streams, published outputs and the default off. [`pkg/flowdsl/bash_test.go`](../../pkg/flowdsl/bash_test.go) covers the flow file.
