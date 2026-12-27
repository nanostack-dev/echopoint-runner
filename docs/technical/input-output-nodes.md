# Input and output nodes

`input` (`spi.KindInput`) and `output` (`spi.KindOutput`) declare a flow's typed caller contract using JSON Schema properties. The runner declares `contract_nodes` on every claim (`controlplane.CapabilityContractNodes`); the control plane refuses contract-node jobs to older runners with `RUNNER_UPGRADE_REQUIRED`.

## Parse-time gates

`flow.ParseOptions` gates both node kinds generically:

- `AllowInputNodes` (default `false`): rejects any `input` node when false.
- `AllowOutputNodes` (default `false`): rejects any `output` node when false.

Additional parse-time invariants:

- A flow may contain **at most one** `input` node and **at most one** `output` node.
- Inline `loop` and `poll` bodies never allow `input` or `output` nodes (enforced both at parse time in `pkg/flow` and at run time via `spi.ModuleExecutionRequest.AllowContractNodes`, which only `ModuleNode` sets to `true`).
- Every property on an `output` node must declare a non-empty name and a non-nil `value`.

## `input` node

```json
{
  "id": "input",
  "type": "input",
  "data": {
    "required": ["email", "seats"],
    "properties": {
      "email": { "type": "string", "format": "email", "description": "User email" },
      "seats": { "type": "integer" },
      "plan": { "type": "string", "enum": ["starter", "pro"], "default": "pro" },
      "api_secret": { "type": "string", "secret": true }
    }
  }
}
```

- Supported JSON Schema `type` values: `string`, `integer`, `number`, `boolean`, `array`, `object` (omitted or `any` skips type checking).
- Supported `format` checks on strings: `email`, `uuid`, `uri` (`url`), `date` (`YYYY-MM-DD`), `date-time` (RFC3339).
- `enum` checks JSON equality against the allowed list.
- At run time, `InputNode.Execute` reads each property from `ctx.FlowInputs[name]`, falls back to `default` when absent or nil, validates `required` (`data.required` or `property.required`), validates type/format/enum, and publishes outputs as `{{<nodeId>.<name>}}`.
- An input that is neither required nor given a value or a `default` is published as `null`, so every declared name is always in the step's outputs. What a later step sees:

  | Use | Value of the empty input |
  | --- | --- |
  | `{{input.nickname}}` in text, a URL, a header or a query parameter | No text. Every other `null` in text is `<nil>` ([template references](template-references.md#forms)). |
  | `{{nickname}}`, the flow input itself, also in a loop or poll body | No text when the caller gave `null`, if the `input` node accepts all the inputs and no step comes before it; otherwise `<nil>`. An input that the caller left out is not a flow input, so the step fails, even when the `input` node has a `default` for it. A body cannot read `{{input.nickname}}`: give it the value through the loop's `items`. |
  | `{{{input.nickname}}}` in a body, a database parameter or `set_variable` | `null`. A copy that `set_variable` or an `output` property makes this way is an ordinary `null`, so it is `<nil>` in text; a copy made with `{{input.nickname}}` is empty text. |
  | A condition or an assertion on it | `empty` holds, `not_empty` does not, and `equals ""` holds. |
  | A `module` binding, `{{input.nickname}}` or `{{{input.nickname}}}` alone | `null`: the called function treats the input as left empty, so it applies its own `default` or fails with `INPUT_REQUIRED`. Any other `null` bound with `{{ref}}` is the text `<nil>`. |
  | A field of it, as `{{input.address.city}}` | The step fails with `step "input" gave no output "address.city"`, because `null` has no fields. Give the input a default object. |
  | A loop's `items` | The loop fails with `loop items resolved to null`. Give the input the default `[]` to skip the loop. |
  | An `output` property with a `type`, as `{{{input.seats}}}` | Fails with `OUTPUT_INVALID`, because `null` is not of that type. |
- A property with `"secret": true` registers its value with `redact.LearnOutput`, masking it as `***` across results, progress events, and errors.
- Error codes (`spi.UserError`): `INPUT_REQUIRED`, `INPUT_INVALID`.

## `output` node

```json
{
  "id": "output",
  "type": "output",
  "data": {
    "properties": {
      "summary": { "type": "string", "value": "{{input.email}}:{{input.plan}}" },
      "seats_allocated": { "type": "integer", "value": "{{{input.seats}}}" },
      "token": { "type": "string", "value": "{{login.token}}", "secret": true }
    }
  }
}
```

- `InputSchema()` infers template references from every property's `value`, so `validateFlowReferences` checks that referenced upstream nodes are connected and declare those outputs.
- At run time, `OutputNode.Execute` resolves each property's `value` via `TemplateResolver`, validates `type`/`format`/`enum`, learns any `"secret": true` value via `redact.LearnOutput`, and propagates `redact.Withhold` if any referenced upstream output was withheld.
- Error codes (`spi.UserError`): `OUTPUT_VALUE_MISSING`, `OUTPUT_RESOLUTION_FAILED`, `OUTPUT_INVALID`.

## Auto-export on `module` calls

When a `module` node omits `output_bindings` (`len(data.output_bindings) == 0`):

- At parse time (`flow.ParseFromJSON`), downstream references `{{<moduleNodeId>.<key>}}` are allowed as open references.
- Before execution (`engine.validateModuleGraph`), the engine resolves the child flow and validates that every downstream `{{<moduleNodeId>.<key>}}` matches a property declared on the child flow's `output` node (failing with `MODULE_OUTPUT_NOT_DECLARED` otherwise).
- At run time (`ModuleNode.exportOutputs`), the module exports all properties produced by the child's `output` node (and fails if that `output` node failed), preserving `redact.Withhold` for secret outputs.
- Explicit `output_bindings` retain their existing behavior for backwards compatibility.
