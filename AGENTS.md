# Echopoint Runner

Go flow execution engine and self-hosted runner. This checkout works independently; Echopoint owns API/control-plane policy and consumes its exported contracts.

- Before implementation or delivery, read [agent workflow](docs/development/agent-workflow.md) and [testing](docs/development/testing.md).
- Before changing scheduling, node data, progress events or result shapes, read [architecture](docs/technical/architecture.md), [domain context](CONTEXT.md) and the capability docs in [the index](docs/README.md). Coordinate the matching Echopoint API/SSE contract and CLI consumer changes.
- Before local startup, read [setup](docs/development/setup.md); for recurring failures, read [troubleshooting](docs/development/troubleshooting.md).
- This repo requires no check on main and releases every push: merge only after `gh pr checks <n> --watch` passes, never over a running or failed check ([postmortem](docs/postmortems/2026-12-09-release-tagged-red-main.md)).
- Before merging or upgrading a consumer, read [deployment and publication](docs/runbooks/deployment.md). Every push to main, including documentation changes, releases a new minor version. The tag does not wait for tests: after a merge, check that the main test run is green and the runner services log the new `main-<sha>` ([postmortem](docs/postmortems/2026-11-19-rejected-lease-test-race.md)). For recovery, read [rollback](docs/runbooks/rollback.md).
- `cmd/runner` is its own module so `tailscale.com` stays out of the root `go.mod` consumers inherit ([tailnet](docs/technical/tailnet.md)); never import it from the root module.
- `pkg/core` is an unconsumed rewrite; implement production behavior in the live packages listed in architecture. Error logs are runner faults; `controlplane.IsTransient` failures log at warn; return failures from user targets or configured conditions as `spi.UserError`, which the engine logs at debug. Optimize JSONPath only with a test or measured need.
- A `{{ref}}` to a null value fails its node with `TEMPLATE_VALUE_MISSING`; never format a template value with `%v`, which renders `<nil>` and once let a `not_equals` pass nil against nil ([postmortem](http://nanostack-dev-1340p:4320/postmortems/01a27c4e-81d3-750a-b47e-8677d139cc85), [template references](docs/technical/template-references.md)).
- Keep instructions and required procedures local; update owning docs in the same PR as the behavior or verified lesson.
