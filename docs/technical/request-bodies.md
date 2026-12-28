# Request bodies

A request node sends its `body` after it resolves `{{…}}` templates. `body_encoding` chooses how:

- Empty (the default): a string body is sent as it is; any other body is sent as JSON. Without a `Content-Type` header, the runner sets `application/json` when the payload is valid JSON.
- `form`: an object body is sent as `application/x-www-form-urlencoded`. Nested objects and lists use brackets, as Stripe and Rails read them: `{"metadata":{"plan":"pro"},"items":[{"price":"price_1"}]}` becomes `metadata[plan]=pro&items[0][price]=price_1`. A string body is taken as already encoded. Without a `Content-Type` header, the runner sets `application/x-www-form-urlencoded`.

The runner encodes a form body after templates resolve. A body encoded beforehand would carry `{{signup.email}}` inside an encoded string, and a resolved `garbage+tag@nanostack.dev` would then read as `garbage tag@…` on the server, because `+` means a space in a form.

A runner older than this support sends a `form` body as JSON. Every claim therefore declares the `form_body` capability ([`controlplane.Capabilities`](../../internal/controlplane/client.go)), and the control plane refuses a job that uses a form body to a claim without it, as it does for `secret_outputs` ([secret redaction](secret-redaction.md)).

A flow file spells it `body_encoding: form` inside the `request` node ([flow files](flow-files.md)).

## Redirects

A step with `follow_redirects: true` sends its body again after a 307 or 308 at the same origin, and never to another one ([redirects](http-calls.md#redirects)).

## Response bodies

The runner parses an `application/json` response as JSON. A type built on it, such as `application/problem+json`, `application/vnd.api+json` or `application/hal+json`, and a type in other letter case stay text in the result, in a `body` output and in a check of the whole body. `json_path` still reads the fields of such a response ([`declaredJSON`](../../pkg/extractors/response_context.go)); `json_path` `$` gives the text. A body that is not valid JSON stays text for every reader.
