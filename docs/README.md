# Documentation

- [Domain vocabulary](../CONTEXT.md)
- [Implemented architecture and contracts](technical/architecture.md), [HTTP calls](technical/http-calls.md), [secret redaction](technical/secret-redaction.md), [request bodies](technical/request-bodies.md), [webhook wait](technical/webhook-wait.md), [email wait](technical/email-wait.md), [database nodes](technical/database-nodes.md), [bash node](technical/bash-node.md), [browser node](technical/browser-node.md), [run tests node](technical/run-tests-node.md), [Tailscale tailnet on a self-hosted runner](technical/tailnet.md), [input and output nodes](technical/input-output-nodes.md), [flow files](technical/flow-files.md), [unrecorded jobs](technical/unrecorded-jobs.md)
- [Template references](technical/template-references.md): `{{ref}}`, `{{{ref}}}` and paths into objects and arrays
- [Parallel execution](parallel-execution-model.md), [dynamic template variables](dynamic-template-variables-reference.md), [ephemeral mode](ephemeral-mode.md)
- [Operators](../pkg/operators/README.md)
- [Setup](development/setup.md), [testing](development/testing.md), [error coverage](development/error-coverage.md), [troubleshooting](development/troubleshooting.md), [agent workflow](development/agent-workflow.md)
- [Deployment and publication](runbooks/deployment.md), [rollback](runbooks/rollback.md)
- [Architecture decisions](adr/README.md)
- Postmortems: [an HTTP/2 stream reset did not reconnect](postmortems/2026-12-27-stream-reset-not-reconnected.md), [runner releases lost the runs in progress](postmortems/2026-12-26-runner-rollout-lost-runs.md), [rejected lease race left v0.112.0 undeployed](postmortems/2026-11-19-rejected-lease-test-race.md), [v0.124.0 released from a lint-red main](postmortems/2026-12-09-release-tagged-red-main.md), [claims stalled 45 s on a silent edge connection](postmortems/2026-12-01-runner-claim-stalled-edge-connection.md)
- [Public API redesign proposal](runner-api-redesign.md): research, not a description of the shipped API.

Existing capability documents keep their published paths and remain authoritative. Add new implemented capability documentation under `technical/`; add new proposals under `research/` and evidence-backed incidents under `postmortems/` only when needed.
