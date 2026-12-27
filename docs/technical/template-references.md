# Template references

Node `data` values reference flow inputs and upstream node outputs through templates. [`TemplateResolver`](../../pkg/node/template_resolver.go) resolves them; [flow validation](../../pkg/flow/validation.go) and the [engine's input assembly](../../pkg/engine/engine.go) apply the same lookup rules. Generated `{{$name}}` values are described in [dynamic template variables](../dynamic-template-variables-reference.md); loop `items` and module `input_bindings` accept them too, and generate each value once, before the loop body or the module runs.

## Forms

| Template | Result |
| --- | --- |
| `{{ref}}` inside text, such as `/accounts/{{ref}}` | The value formatted as text. |
| `{{{ref}}}` as the whole value | The value with its type kept: an array stays an array, an object stays an object. |
| `{{ref}}` as the whole loop `items` value | The same as `{{{ref}}}`, so `"items": "{{list_users.ids}}"` iterates the array. |

A reference to `null` is resolved. `{{{ref}}}` is `null`. In text, `{{ref}}` depends on where the `null` comes from:

| `null` | In text | Example |
| --- | --- | --- |
| An [optional input](input-output-nodes.md#input-node) left empty in the flow or function that runs | No text | `/users/{{input.nickname}}` is `/users/` |
| Any other: an answer, a query result, a returned or copied value, a flow input that no `input` node declares | `<nil>` | `/orders/{{create.id}}` is `/orders/<nil>` |

The second row is deliberate: an address or a path that lost its last part can name more than the flow means, such as `DELETE /orders/`. A header, a query parameter and a browser step format a lone `{{{ref}}}` in the same two ways; a redis argument that is one lone `{{{ref}}}` to `null` is always empty text.

The engine tells the two apart, not the value: [`ExecutionContext.EmptyInputs`](../../pkg/spi/node.go) names the references to optional inputs left empty, and a loop or poll body inherits the names of the flow inputs it reads. Results and events carry a plain `null`.

An unresolved reference is left unchanged: `{{ref}}` stays in the text and `{{{ref}}}` returns the original string.

A loop iterates an array `items` element by element, the `results` of another loop included. Any other value is one item, because a `json_path` output whose wildcard matches one element, such as `$.items[*]` over a one-item array, yields that element rather than a one-element array. A loop whose `items` is null fails with `loop items resolved to null`; one whose `items` still contains an unresolved reference fails with `loop items did not resolve`.

## References

- `node_id.output` reads a declared output of an upstream node.
- `name` reads a flow input. A loop body receives the current item and index as the flow inputs `item` and `index`, or the names set by `item_var` and `index_var`.
- A flow input whose name contains a dot, such as the launch-injected `webhook.url`, is read as that input when no node with the first segment's ID has run.

## Paths into values

A reference may continue past an output or input into its value. Object fields are selected by name and array elements by zero-based index:

| Reference | Value read |
| --- | --- |
| `{{item.id}}` | Field `id` of the current loop item. |
| `{{{item.tags}}}` | The array in field `tags`, with its type kept. |
| `{{list_accounts.accounts.0.id}}` | Field `id` of the first element of the `accounts` output of `list_accounts`. |

The lookup rules are:

1. A key equal to the whole reference wins, so an existing dotted key keeps its value.
2. Otherwise the longest dotted prefix that is a key is used. Keys may contain dots, such as `list_accounts.accounts`, so the longest match is taken before walking.
3. The remaining segments walk into that value. A missing field, a non-numeric or out-of-range index, or a scalar with segments left makes the reference unresolved.
4. The namespace is chosen once. A reference rooted at a step that has published outputs reads only that step's outputs, never a flow input of the same name; otherwise a flow input owns the path, even when a field is missing, so the miss is reported as a missing input rather than blamed on a skipped step.

Walking works on any slice, array or string-keyed map, so Go callers passing `[]string` or a webhook wait's `map[string]string` headers get the same access as decoded JSON. Assertion expected values, including an sse node's per-event assertions, and webhook expectations resolve references with the same rules; an sse node lists the references in its expected values among its inputs.

A path segment cannot contain a dot, so a field whose own name contains one, such as `pick.account_id` in an element of a loop's `results`, cannot be selected by a path; reference the whole element with `{{{loop.results.0}}}` instead.

Flow validation accepts a path when its root is a known flow input or a declared upstream output; it cannot check the fields inside the value, which are only known at run time. A child module is validated with every input it will receive: those inherited from its parent, its bindings and its flow's overrides. `{{$name}}` dynamic variables are never walked.
