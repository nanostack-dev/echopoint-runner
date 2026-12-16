# Database nodes

A database step writes to a customer's private PostgreSQL, Redis or Valkey and shows that the write worked. It is a `postgres` or `redis` node ([`pkg/node/postgres_node.go`](../../pkg/node/postgres_node.go), [`pkg/node/redis_node.go`](../../pkg/node/redis_node.go)). Echopoint fills the node at launch: `url` is a template that names a secret flow input such as `{{DATABASE_MAIN_URL}}` (the connection URL, password included) and `writes_allowed` comes from the connection. Every claim declares the capabilities `postgres_node`, `redis_node` and `postgres_rollback` ([`controlplane.Capabilities`](../../internal/controlplane/client.go)); the prod API accepts all three.

A database step runs only on a self-hosted runner or the CLI. On a Cloud job (`CLOUD_JOB_ID` set, [`clouddial.Job`](../../pkg/clouddial/dial.go)) both nodes fail before dialing with `DATABASE_NEEDS_SELF_HOSTED_RUNNER`: the Cloud address filter covers HTTP only, and a customer's database sits on a private address.

## Invariants

- The URL and its password never appear in a result, an error, an event or a log line ([secrets](#secrecy)).
- A value reaches the database only as a bound parameter or argument, never as SQL or command text.
- A statement or command is never retried once it was sent. An outcome the runner cannot know fails the step with `DATABASE_OUTCOME_UNKNOWN`. The nodes retry nothing themselves; the opt-in `runner.Retry` middleware would re-run any node that returns an error, so a caller must not install it for flows with database steps. Nothing in this repository installs it; the CLI, which embeds the runner, is not verified here.

The flow file writes these nodes as `postgres:` and `redis:` ([flow files](flow-files.md#database-steps)). The stored shape has `statement` or `command`, `params` or `args`, `timeout_ms` and `integration.id`; `url` and `writes_allowed` are filled at launch.

## postgres node

| Field | Meaning |
| --- | --- |
| `url` | Template. `postgres://` or `postgresql://`. |
| `statement` | One SQL statement with `$1`..`$n` placeholders. Not a template: a statement containing `{{` is rejected when the flow is decoded, with a message that says to pass values as params. A flow may store an inline statement (`VALUES ({{signup.email}})`); Echopoint lowers it to placeholders and params before a claim ([flow files](flow-files.md#database-steps)), so the runner never receives one. |
| `params` | Each value is template-resolved like a request node's, then bound. `{{{ref}}}` (triple braces) keeps the referenced value's type; `{{ref}}` is text, so `{{insert.id}}` binds as text and the server converts it to the placeholder's type. A whole JSON number binds as an integer. |
| `writes_allowed` | Default `false`. |
| `transaction` | Absent, or `rollback`: set only by an Echopoint step run. The statement runs in a transaction that is always rolled back, and the result reports `rolled_back: true`. |
| `timeout_ms` | Default 10000, at most 60000. Bounds the whole step: connect and statement. |

One connection per execution, closed after it. The runner sets `application_name=echopoint-runner` and, when `writes_allowed` is false, `default_transaction_read_only=on`. The statement runs with the extended protocol (described, then executed), so a string of several statements fails with `DATABASE_STATEMENT_FAILED` (`42601`). A read-only step also runs inside `BEGIN READ ONLY` and is always rolled back. The session default alone was not enough: verified on PostgreSQL 17, `DO $$ BEGIN SET default_transaction_read_only = off; COMMIT; INSERT ...; END $$` wrote on a session-only read-only step. Inside the transaction block a `DO` block cannot commit, and the rollback undoes anything the read-only mode misses. Side effects outside the transaction remain (a sequence's `nextval`, `pg_notify`, `dblink`); a role without write privileges is the strict form.

A rollback preview (`transaction: rollback` with `writes_allowed` true) runs the statement inside `BEGIN` and always sends `ROLLBACK`, after an error or a timeout too, so the step returns the rows it would write and keeps nothing (`it/postgres_node_test.go`, `Test_PostgresNode_RollbackPreviewKeepsNothing`). The same side effects outside the transaction remain. A statement that cannot run in a transaction block (`VACUUM`, `CREATE DATABASE`) fails with `DATABASE_STATEMENT_FAILED` (`25001`). The capability `postgres_rollback` tells Echopoint this build honours the field: an older runner would ignore it and keep the writes.

### Result

The assertion context and the node outputs hold:

```json
{"rows_affected": 1, "rows": [{"id": 7, "name": "Ada"}], "command": "INSERT 0 1", "rows_truncated": false}
```

`$.rows[0].id`-style JSONPath outputs and assertions work as on a request response body, and `{{node.rows_affected}}` and `{{node.rows.0.id}}` reference the outputs `rows_affected` and `rows`. The result also reports `statement`, the resolved `params`, `rows`, `rows_affected`, `rows_truncated`, `command`, `duration_ms` and `columns`: the result columns in the statement's order, duplicates included, each as `{"name", "type"}` (the type's name, or its OID when pgx does not know it), left out when the statement returns no columns. A row is an object, which keeps neither the order nor a duplicate name; Echopoint's SQL tab draws its columns from this list. `columns` is not part of the assertion body.

- At most 100 rows are kept. The statement still runs to its end; `rows_truncated` is true beyond 100 and `rows_affected` counts every row of the command tag (`SELECT 150`).
- A column name that repeats keeps its last value.
- Values: `uuid` as text, `timestamp` and `timestamptz` as RFC 3339 with nanoseconds in UTC, `date` as the midnight timestamp, `time` as `HH:MM:SS[.ffffff]`, `"char"` (such as `pg_class.relkind`) as its one letter (`""` when empty), `interval` as `{months, days, microseconds}`, `numeric` as a string of its exact digits (a number would round), `bytea` as base64, `json` and `jsonb` as their decoded value, arrays as nested lists (multi-dimensional arrays keep their dimensions), types that write themselves (`inet`, `macaddr`) as text, and `NULL` as null. Integers stay integers; a JSON consumer past 2^53 needs a decoder that keeps them.

### Errors

| Code | When |
| --- | --- |
| `DATABASE_UNREACHABLE` | Any failure before the statement was sent: DNS, refused connection, TLS, authentication, the timeout while connecting. |
| `DATABASE_WRITES_NOT_ALLOWED` | SQLSTATE `25006` on a step whose `writes_allowed` is false. Nothing was written. |
| `DATABASE_STATEMENT_FAILED` | Any other server error. The message carries the SQLSTATE and the server message. |
| `DATABASE_OUTCOME_UNKNOWN` | The deadline ended the step after the statement was sent, the connection was lost after it, or a returned row could not be read. The statement may have taken effect. |
| `DATABASE_INPUT_INVALID` | The URL does not resolve to a URL of the node's scheme, or a template does not resolve. |

The deadline is checked before the server error: a statement the runner stopped waiting for may still run.

## redis node

| Field | Meaning |
| --- | --- |
| `url` | Template. `redis://` or `rediss://`. |
| `command` | One token matching `^[A-Za-z][A-Za-z0-9_.\|-]*$`. Not a template. |
| `args` | Each value is template-resolved, formatted with `FormatTemplateValue` (a `{{{ref}}}` null becomes empty text; a `{{ref}}` to null fails the step, see [template references](template-references.md)) and sent as one bulk string. |
| `writes_allowed` | Default `false`. |
| `timeout_ms` | Default 5000, at most 60000. Dial, read and write each use it, and the whole step is bound by it. |

One client and one connection per execution, closed after it, RESP2, no client retries (`MaxRetries -1`). The runner sends `PING` first; a failure, including `NOAUTH` and `WRONGPASS`, is `DATABASE_UNREACHABLE` and nothing else was sent.

### Refused commands

These are refused at decode with `DATABASE_COMMAND_REFUSED`, in any letter case, also as `NAME|sub`: `FLUSHALL FLUSHDB CONFIG SHUTDOWN DEBUG MODULE SCRIPT EVAL EVALSHA EVAL_RO EVALSHA_RO FUNCTION FCALL FCALL_RO ACL MONITOR SUBSCRIBE PSUBSCRIBE SSUBSCRIBE SYNC PSYNC REPLICAOF SLAVEOF MIGRATE CLUSTER FAILOVER SAVE BGSAVE BGREWRITEAOF`.

### Read-only

With `writes_allowed` false the runner asks the server `COMMAND INFO <command>` and refuses with `DATABASE_WRITES_NOT_ALLOWED` when its flags contain `write` or the server does not know the command. A command with subcommands (`XGROUP`, `XINFO`) is judged by `COMMAND INFO <command>|<first arg>`; one without a first arg is refused. `COMMAND INFO` does not flag `PUBLISH` and `SPUBLISH`, so both are refused by name. The lookup writes nothing; its failure is `DATABASE_UNREACHABLE`.

### Result

`{"reply": value}` is the assertion context and the output `reply`. The result reports `command`, the resolved `args`, `reply` and `duration_ms`. A nil reply (`GET` of a missing key) is null. Text, integers, floats, booleans, arrays and maps convert recursively; text that is not valid UTF-8 has its bad bytes replaced.

### Errors

| Code | When |
| --- | --- |
| `DATABASE_UNREACHABLE` | The connection or `PING` failed, or the `COMMAND INFO` lookup failed. |
| `DATABASE_WRITES_NOT_ALLOWED` | Read-only step, write command (see above). Nothing was sent. |
| `DATABASE_COMMAND_FAILED` | An error reply from the server (`WRONGTYPE`, `ERR`); the message is the server's. |
| `DATABASE_OUTCOME_UNKNOWN` | The deadline ended the step, or the connection was lost, after the command was sent. |
| `DATABASE_INPUT_INVALID` | As for postgres. |

## Network seam

Both nodes open every connection through one function, `databaseDialer` ([`database_common.go`](../../pkg/node/database_common.go)): a `net.Dialer` bounded by the step timeout, handed to pgx as `ConnConfig.DialFunc` and to go-redis as `Options.Dialer`. The postgres node also stops pgx from resolving the host itself (`LookupFunc` returns the host unchanged), so the host name reaches the dialer. A different network replaces that one function.

## Secrecy

`url` is a secret flow input, so the run masks its whole value by value ([secret redaction](secret-redaction.md)). The nodes add three guards, because a driver error repeats the URL:

- Error text is built by the node and sanitized: the full URL, the `user:password` pair, and the password raw, percent-decoded and as a `password=` query value are replaced with `***` (`databaseSecrets.sanitize`). A `UserError` carries no driver cause, because `UserError.Error` repeats it. The sanitizer also reads a URL `net/url` refuses, such as a bad port, whose parse error repeats the whole URL.
- The result's `inputs` are sanitized the same way, so a URL passed as a plain input (not declared secret) is masked too.
- The URL and a password of at least `redact.MinLearnedLength` characters are learned into the run's redactor; a shorter password is left out because learning it would withhold the node's whole report, and the sanitizer already covers every text the node writes.

The data a node returns (`rows`, `reply`) is also an output, so when a secret output of a database node is withheld (a value shorter than `redact.MinLearnedLength`) the redactor masks `rows` or `reply` in the node's outputs and in `final_outputs`, as it does the body outputs of an email wait. A downstream node that copies the data into its own inputs is masked by value only. The resolved URL is never logged, and the messages for a URL the driver cannot parse carry no driver text. Tests: [`pkg/node/database_nodes_test.go`](../../pkg/node/database_nodes_test.go) (sanitizer and classification), [`pkg/runner/database_redaction_test.go`](../../pkg/runner/database_redaction_test.go) (a run through `runner.Run` with and without a declared secret, results, events, errors and logs) and [`it/`](../../it/postgres_node_test.go) (real servers).

## Known limits

- One statement or command per step. A transaction across steps is not possible: each step opens its own connection.
- Read-only does not stop effects outside the transaction (sequences, `pg_notify`, `dblink`). Give the connection a role without write privileges when that matters.
- Result values past the 100-row cap are dropped, not paged.
- A connection pooler that rejects startup parameters (`default_transaction_read_only`) rejects the step as `DATABASE_UNREACHABLE`.

Integration coverage: [testing](../development/testing.md#database-nodes).
