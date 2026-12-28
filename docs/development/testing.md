# Testing

Run from the repository root:

```sh
go test ./...
golangci-lint run --path-mode=abs
```

Use golangci-lint v2.14.0, matching the pinned CI version. A floating linter
release can reject the configuration before linting any code.

The [CI workflow](../../.github/workflows/go.yml) runs lint, then `gotestsum -- ./...`. The `it` package starts WireMock through Testcontainers and needs a working Docker daemon; the database node tests also start `postgres:17-alpine`, `redis:7-alpine` and `valkey/valkey:8-alpine` the first time a test needs one (first run pulls the images); [its setup](../../it/shared/test_setup.go) owns container configuration. A container startup failure means integration coverage is unavailable, not that engine assertions passed.

The [PR body lint](../../.github/workflows/pr-body-lint.yml) fails a pull request whose description uses a closing keyword (`fix`, `close`, `resolve`) on an issue or pull request reference: merging would close that item, even in another repository. Cite other items with "see"; editing the description re-runs the check.

CI also runs `TestClaimBodyMatchesEchopointSpec` (the nested module [`contracttest`](../../contracttest/claim_contract_test.go)) with `ECHOPOINT_OPENAPI_URL=https://api.echopoint.dev/openapi.yaml`: it sends a real claim (`POST /runner/jobs/next`) to a stub and validates it with kin-openapi, the validator the API uses, against the spec prod serves. A capability or claim field the prod API would refuse with 400 fails the PR; the CLI's ephemeral claim declares the same [`Capabilities()`](../../internal/controlplane/client.go), so it is covered too. Ship the API change (for example a `RunnerCapability` enum value) to prod first, then rerun the check ([postmortem](https://github.com/nanostack-dev/echopoint/blob/main/docs/postmortems/2026-11-10-runner-capability-enum.md)). Without the variable the test skips, so `go test ./...` works offline. It is its own module so kin-openapi stays out of the runner's `go.mod`: a requirement there, even for one test, raises the kin-openapi of every module importing the runner through minimal version selection. Runner v0.122.0 to v0.126.0 did that, and kin-openapi v0.153.0 stopped the Echopoint API's request validator from filling schema defaults. Keep test-only dependencies of this kind in `contracttest`:

```sh
cd contracttest && ECHOPOINT_OPENAPI_URL=https://api.echopoint.dev/openapi.yaml go test -count=1 ./...
```

The runner binary and its tailnet join are the nested module `cmd/runner`; `go test ./...` from the root skips it. CI lints it and runs its tests with the race detector:

```sh
cd cmd/runner && golangci-lint run --path-mode=abs && go test -race ./...
```

The [tailnet test](../technical/tailnet.md#tests) runs Tailscale's control server and DERP relay in-process and needs no network access or auth key.

For a focused engine change, run the relevant `pkg/engine`, node, result or execution-event tests first, then the complete suite. Contract work must also verify the Echopoint progress/SSE consumer and CLI flow-run result fixtures. Preserve the initial-input, skip-reason, assertion, module and output regressions already in the suite.

Documentation changes: check relative links, compare commands with the source/workflows above, and run `git diff --check`. There is no repository Markdown linter configured.

Pull-request checks run for every target branch, including intermediate `gh stack`
branches. This validates each stack entry before it is ready for review; publishing
and deployment remain restricted by their existing workflow conditions.

## Bash node

[`pkg/node/bash_node_test.go`](../../pkg/node/bash_node_test.go) and [`pkg/runner/bash_test.go`](../../pkg/runner/bash_test.go) run real `bash` processes and need bash on `PATH`; they build only on Linux and macOS. The contract test validates a claim with `bash_node` declared too, so it fails until the prod API serves that `RunnerCapability` value.

```sh
go test ./pkg/node ./pkg/runner -run Bash -count=1
```

## Browser node

The browser tests start a real Chromium. Without one they skip, except in CI (`CI` set), where they fail. Install the build that saltimbanque pins with:

```sh
go run github.com/nanostack-dev/saltimbanque/cmd/saltimbanque install
go test ./pkg/node ./pkg/runner -run Browser -count=1
```

The tests of a converted video need ffmpeg and skip without it. The browser image has a small one of its own, so run them inside the image after a change of [`Dockerfile.browser`](../../Dockerfile.browser) or of saltimbanque:

```sh
docker build -f Dockerfile.browser -t runner-browser .
mkdir -p dist && CGO_ENABLED=0 GOOS=linux go test -c -o dist/node.test ./pkg/node
docker run --rm --init -v "$PWD/dist:/dist" --entrypoint /dist/node.test \
  -e SALTIMBANQUE_CHROMIUM=/usr/local/bin/chrome-headless-shell runner-browser -test.run BrowserVideo -test.v
```

The contract test validates a claim with `browser_node`, `browser_page_settings`, `browser_video`, `browser_page_errors` and `browser_session` declared too, so it fails until the prod API serves those `RunnerCapability` values.

## Database nodes

Unit tests in `pkg/node` (`database_nodes_test.go`) and `pkg/runner` (`database_redaction_test.go`) need no Docker. The integration tests ([`it/postgres_node_test.go`](../../it/postgres_node_test.go), [`it/redis_node_test.go`](../../it/redis_node_test.go)) run flows through `runner.Run` against containers started by [`it/shared/database_containers.go`](../../it/shared/database_containers.go). To run the core write, read and read-only scenarios against a server of your own too, set `ECHOPOINT_TEST_POSTGRES_URL` or `ECHOPOINT_TEST_REDIS_URL` (a connection URL with write access); the tests create a table or keys named `echopoint_runner_it_<random>` and remove them. Both tests skip when the variable is unset.

```sh
go test ./it -run 'Postgres|Redis' -count=1
```
