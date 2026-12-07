# Testing

Run from the repository root:

```sh
go test ./...
golangci-lint run --path-mode=abs
```

Use golangci-lint v2.14.0, matching the pinned CI version. A floating linter
release can reject the configuration before linting any code.

The [CI workflow](../../.github/workflows/go.yml) runs lint, then `gotestsum -- ./...`. The `it` package starts WireMock through Testcontainers and needs a working Docker daemon; [its setup](../../it/shared/test_setup.go) owns container configuration. A container startup failure means integration coverage is unavailable, not that engine assertions passed.

The [PR body lint](../../.github/workflows/pr-body-lint.yml) fails a pull request whose description uses a closing keyword (`fix`, `close`, `resolve`) on an issue or pull request reference: merging would close that item, even in another repository. Cite other items with "see"; editing the description re-runs the check.

CI also runs `TestClaimBodyMatchesEchopointSpec` with `ECHOPOINT_OPENAPI_URL=https://api.echopoint.dev/openapi.yaml`: it sends a real claim (`POST /runner/jobs/next`) to a stub and validates it with kin-openapi, the validator the API uses, against the spec prod serves. A capability or claim field the prod API would refuse with 400 fails the PR; the CLI's ephemeral claim declares the same [`Capabilities()`](../../internal/controlplane/client.go), so it is covered too. Ship the API change (for example a `RunnerCapability` enum value) to prod first, then rerun the check ([postmortem](https://github.com/nanostack-dev/echopoint/blob/main/docs/postmortems/2026-11-10-runner-capability-enum.md)). Without the variable the test skips, so `go test ./...` works offline:

```sh
ECHOPOINT_OPENAPI_URL=https://api.echopoint.dev/openapi.yaml go test -count=1 -run TestClaimBodyMatchesEchopointSpec ./internal/controlplane/
```

For a focused engine change, run the relevant `pkg/engine`, node, result or execution-event tests first, then the complete suite. Contract work must also verify the Echopoint progress/SSE consumer and CLI flow-run result fixtures. Preserve the initial-input, skip-reason, assertion, module and output regressions already in the suite.

Documentation changes: check relative links, compare commands with the source/workflows above, and run `git diff --check`. There is no repository Markdown linter configured.

Pull-request checks run for every target branch, including intermediate `gh stack`
branches. This validates each stack entry before it is ready for review; publishing
and deployment remain restricted by their existing workflow conditions.
