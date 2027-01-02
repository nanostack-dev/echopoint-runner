# Flow files

[`pkg/flowdsl`](../../pkg/flowdsl) compiles a YAML flow file into the create-flow JSON the Echopoint API accepts, and decompiles a stored flow back into a file. It is a separate Go module: Echopoint pins it in two `go.mod` files and the echopoint CLI embeds it, so a change here reaches them only after a `pkg/flowdsl/vX.Y.Z` tag and their pin bump ([deployment](../runbooks/deployment.md)). [`pkg/flowdsl/wire`](../../pkg/flowdsl/wire/types.go) is a hand-maintained subset of Echopoint's OpenAPI models; a node field it lacks is dropped on decompile.

The full key reference for authors lives with the consumers: Echopoint's MCP flow-file reference (`internal/mcp/reference.go`) and the CLI's `docs/flows.md`.

## `on_failure`

`on_failure: <node>` compiles to an edge of type `failure`. The target runs only when the source node fails; when the source succeeds or is skipped, the target is skipped as `routed_away_by_branch`, and a chain reached only through it is skipped too (with `not_reachable_after_main_phase`, as below a routed-away branch arm). The target needs `run_when: always`, because an on_success node is skipped after any upstream failure; compile warns otherwise. The [parallel execution model](../parallel-execution-model.md#failure-edges-on_failure) owns the scheduling rule.

## Request fields

A `request` node takes `method`, `url`, `headers`, `query`, `body`, `body_encoding`, `timeout_ms` and `follow_redirects`. `body_encoding` accepts only `form` and lowers to the node's `data.body_encoding` ([request bodies](request-bodies.md)); any other value is a compile error. Decompile writes it back when the stored node has it.

`follow_redirects` is `true` or `false`; any other value is a compile error. It says whether the step follows a redirect or gives the 3xx as its result, which is also what an absent field means ([redirects](http-calls.md#redirects)). An absent field stays absent in the stored node. An `sse` node takes it too, and so does an `integration` node with an `operation`; one with an `event` sends no request and refuses it.

```yaml
nodes:
  download:
    request:
      method: GET
      url: https://api.example.com/files/1
      follow_redirects: true
```

A CLI that embeds a flowdsl older than this field refuses a file that carries it with `node "<id>": unknown field "body_encoding"`. Before this field, decompile dropped it, so a pulled and pushed form-body flow sent JSON.

## Stream fields

An `sse` node takes `method`, `url`, `headers`, `timeout_ms`, `max_events`, `completion_event`, `stop_on_assertion_failure`, `allow_no_events` and [`follow_redirects`](#request-fields). The last three are booleans; any other value is a compile error. `allow_no_events` lets a node with checks pass when the stream sends no event ([sse nodes](architecture.md)).

## Database steps

A `postgres` or `redis` node is a [database step](database-nodes.md). The file names the database package and the statement or command; launch fills the connection URL and whether writes are allowed from the database connection, so neither belongs in the file.

```yaml
nodes:
  save:
    postgres:
      database: postgres        # optional, default postgres; stored as data.integration.id
      statement: INSERT INTO users (email) VALUES ($1) RETURNING id
      params: ["{{$email}}"]
      timeout_ms: 5000          # optional, 1 to 60000
    expect: ["$.rows_affected equals 1"]
    outputs:
      id: $.rows[0].id
    next: cache
  cache:
    redis:
      database: valkey          # optional, default redis
      command: SET
      args: ["user:{{save.id}}", "{{$email}}"]
    expect: ["$.reply equals OK"]
```

`save` compiles to this node (`cache` is the same shape with `command`, `args` and `type: "redis"`):

```json
{"id":"save","type":"postgres","display_name":"save","run_when":"on_success",
 "assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.rows_affected"},"operator_type":"equals","operator_data":{"value":"1"}}],
 "outputs":[{"name":"id","extractor":{"type":"json_path","path":"$.rows[0].id"}}],
 "data":{"integration":{"id":"postgres"},"params":["{{$email}}"],"statement":"INSERT INTO users (email) VALUES ($1) RETURNING id","timeout_ms":5000}}
```

A postgres `statement` is written in one of two styles: `$1`..`$n` placeholders with `params`, as above, or inline values with no `params`:

```yaml
  save:
    postgres:
      statement: INSERT INTO users (email, note) VALUES ({{$email}}, 'from {{signup.id}}') RETURNING id
```

The file and the stored node keep the statement as written; Echopoint turns each inline value into a bound `$n` parameter at launch with [`sqltemplate.Lower`](../../pkg/flowdsl/sqltemplate/sqltemplate.go), so the runner receives `VALUES ($1, $2)` and `params` `["{{$email}}", "from {{signup.id}}"]`. A quoted literal that holds a template becomes one parameter with the literal's text; the same template used twice reuses its placeholder. Compile lowers the statement only to check it, and its references are checked like any other. It refuses inline values together with `params`, a statement that mixes `$n` with inline values, and a template inside a quoted name, a dollar-quoted body, an `E''`, `U&''`, `B''` or `X''` string or a comment, or one that is part of a name (`tbl_{{x}}`), with the line and column. Tests: [`sqltemplate_test.go`](../../pkg/flowdsl/sqltemplate/sqltemplate_test.go).

Compile refuses a `statement` or `command` that is missing, a `command` that contains `{{` (pass values in `args`), a `url` or `writes_allowed` key, a `timeout_ms` that is not 1 to 60000, `params` or `args` that is not a list, and a `status` check (a database step has no status code; assert on a result path). The node publishes `rows_affected`, `rows`, `command` and `rows_truncated` (postgres) or `reply` (redis) for `{{node.name}}` references, whether or not the file lists them. Decompile leaves out `database` when it is the default. Wire types: [`wire/types.go`](../../pkg/flowdsl/wire/types.go); tests: [`database_test.go`](../../pkg/flowdsl/database_test.go).

## Bash steps

A `bash` node is a [bash step](bash-node.md). The file writes its `command`, `env` and `timeout_ms`, the same fields as the stored node:

```yaml
  seed:
    bash:
      command: |
        ./seed.sh "$USER_ID"
      env:
        USER_ID: "{{signup.id}}"   # env values are templates; the command is not
      timeout_ms: 120000           # optional, default 60000, at most 600000
    expect: ["$.exit_code equals 0"]
```

Compile refuses a missing or blank `command`, one longer than 64 KiB or containing `{{` (pass values in `env`), an `env` that is not a map, has more than 32 entries, a key that does not match `^[A-Z_][A-Z0-9_]*$` or that the runner reserves (`PATH`, `HOME`, `LANG`, `BASH_ENV`, `ENV`, `SHELLOPTS`, `BASHOPTS`, `IFS`, `PS4`, `LD_*`, `DYLD_*`), or a value that is not a string, a `timeout_ms` that is not 1 to 600000, and a `status` check. `env` values are checked as references like any other template. The node publishes `exit_code`, `stdout`, `stderr`, `stdout_truncated`, `stderr_truncated` and `duration_ms` for `{{node.name}}` references, whether or not the file lists them. Decompile writes `env` keys sorted. The Echopoint contract has no bash node kind yet, so [`wire.BashFlowNode`](../../pkg/flowdsl/wire/types.go) is the shape the runner reads. Tests: [`bash_test.go`](../../pkg/flowdsl/bash_test.go).

## Browser steps

A `browser` node is a [browser step](browser-node.md). The file writes the same fields as the stored node, with the steps in the [format of saltimbanque](https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md):

```yaml
  checkout:
    browser:
      base_url: https://shop.example
      steps:
        - goto: /login
        - fill: textbox "Email"
          value: "{{signup.email}}"
        - click: button "Sign in"
        - expect: heading "Your orders"
        - read: {testid: order-id}
          save_as: order
    next: report                      # reads {{checkout.values.order}}
```

saltimbanque reads and checks the steps ([`steps.ParseNode`](https://pkg.go.dev/github.com/nanostack-dev/saltimbanque/steps#ParseNode)), the same code that runs them, and each problem carries its line in the flow file. The page settings (`device`, `mocks`, `http_credentials`, `overlays` and the [others](browser-node.md#data)) stand beside `steps`, as at the top of a step file. So do [`video`](browser-node.md#video) and [`fail_on_page_errors`](browser-node.md#errors-of-the-page), which are `true` or their settings. Compile also refuses the keys `name`, `inputs` and `browser` (the steps run in Chromium), a permission that the node does not grant, more than 50 mocks, more than 200 steps, more than 7 `screenshot` steps, steps of more than 1 MiB, a `timeout_ms` over 600000, an `upload` of a name that is not in `files`, a file without a `filename` and `content`, and a `status` check. It warns about a file that no step uploads, and about `video` in the body of a loop or a poll, where nothing is recorded. The node publishes `values`, `final_url`, `title` and `duration_ms`. `{{steps.name}}` inside the steps is a value that a `read` step saved, not a reference to a node. The stored node keeps targets as objects (`{"role": "button", "name": "Sign in"}`); decompile writes the short forms back. The `json` of a mock keeps its values to the last digit, but its keys come back in alphabetical order. The size of a mock once its names have values is checked only when the node runs. Tests: [`browser_test.go`](../../pkg/flowdsl/browser_test.go). `keep_downloads` is a key of the node and not of a step file: compile takes `without_secrets`, `all` and `none`.

## Run tests steps

A `run_tests` node is a [Run tests step](run-tests-node.md): it runs test flows, each as a run of its own, and waits for their verdict. The file writes the same fields as the stored node:

```yaml
name: deploy-anchor
role: automation
nodes:
  tests:
    run_tests:
      tags: [anchor]               # tests with these tags
      tag_match_mode: any          # or all
      flow_ids: []                 # tests chosen by hand, added to those of the tags; at most 200
      workspace_id: ws_tests       # default: the workspace of this flow
      environment_key: dev         # default: the environment of this run
      runner_type: cloud           # or self_hosted; default: what a launch of the test takes
      parallel: 3                  # 1 to 50
      min_tests: 1                 # fewer tests: the step fails and starts nothing
      on_failure: run_all          # or stop: start no more tests after a failure
      timeout_ms: 600000           # 1000 to 3600000
```

Only `tags` or `flow_ids` is required. An absent field stays absent in the stored node, because Echopoint owns the defaults. Compile refuses a step without either, one in a flow without `role: automation`, one in a loop or poll body, a value outside the ranges above, and a `status` check. No field is a template. The node publishes `total`, `passed`, `failed` and `tests` for `{{node.name}}` references, whether or not the file lists them. Tests: [`run_tests_test.go`](../../pkg/flowdsl/run_tests_test.go).

## Flow header: role

`role` is `test`, `function` or `automation`; an absent role means `test`. No tag picks an automation, and only an automation may have a `run_tests` step. A `module` that names a flow file compiles only when that file has `role: function`; for a module with a flow id, only Echopoint can tell.

Flow files have no `event` step yet, so an automation that starts on an event does not decompile (`unknown kind "event"`).

## Flow header: absent and empty differ

`description` and `tags` lower only when the file writes them. An absent key leaves `description` and `tags` out of the create request. A key written empty (`description: ""`, a YAML null such as `description:` or `description: ~`, or `tags: []`) lowers to `"description": ""` (on the request and its `flow_definition`) and `"tags": []`, so an update can tell "clear it" from "keep it". Only `tags: []` clears tags: a YAML null `tags:` or `tags: ~` is the compile error `tags: line N: expected a list`, because a stray empty key that cleared tags could drop a flow from a tag-selected monitor. `role` needs no empty form: write `role: test` to stop a flow being a function or an automation.

Echopoint decides what an update from a file does with an absent key; flowdsl only keeps the difference.

## Compile refusals

Compile reports these as Error diagnostics, so the file produces no flow:

| Check | Message |
| --- | --- |
| An edge (`next`, a branch `target` or `default`, or `on_failure`) leads back to a node on its own path, including a node to itself | `node "b" next "a" makes a cycle: a -> b -> a` |
| The file holds a second YAML document after `---` (a trailing empty `---` or `...` is allowed) | `the file holds more than one YAML document; write one flow per file` |
| A tag that, trimmed and lowercased, does not match `^[a-z0-9][a-z0-9._:/-]{0,19}$` | `tag "has space" is invalid: tags must be lowercase, 1-20 characters, and match [a-z0-9][a-z0-9._:/-]*` |
| More than 32 distinct tags after lowercasing | `a flow may have at most 32 tags, got 33` |

The engine counts every edge type before it starts a node, so a cyclic graph never runs: the run fails with `cycle detected or unreachable nodes` ([`pkg/engine`](../../pkg/engine/execution.go)). A poll or loop body is its own graph and is checked on its own; repeat work with those nodes, never with a back edge. Before this check a cyclic file compiled, saved and failed only at run time.

Before the document check, compile read only the first document and dropped everything after `---` without a diagnostic.

The tag checks copy Echopoint's canonical rule in `internal/feature/flows/tags.go` (`normalizeTags`); change both together. Compile cannot check the per-organization limit of 100 distinct tags, which only a save knows. Before the tag check, an invalid tag compiled and failed only at save with 400 `INVALID_TAG`; once Echopoint pins this flowdsl, a save from source refuses it earlier with 400 `INVALID_FLOW_DEFINITION` carrying the message above.

A flow saved as JSON (the UI, or `create_flow` with a `flow_definition`) does not go through flowdsl, so Echopoint's save path still accepts a cyclic graph until it gets its own check.
