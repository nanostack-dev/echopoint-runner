# Local setup

Use the Go version in [go.mod](../../go.mod), currently 1.27.5. Docker is required for the WireMock integration suite; tests and builds do not need sibling repositories. Install `golangci-lint` for linting; CI's tool setup is in [go.yml](../../.github/workflows/go.yml).

From this repository root:

```sh
go mod download
go -C cmd/runner build -o /tmp/echopoint-runner .
/tmp/echopoint-runner --help
```

For a long-lived local runner, copy [.env.example](../../.env.example) to an untracked `.env`, then supply a real organization ID, runner API key and runner ID through your approved secret mechanism. Confirm the API target before starting:

```sh
go -C cmd/runner build -o /tmp/echopoint-runner . && /tmp/echopoint-runner serve
```

`cmd/runner` is its own module (it carries the Tailscale client), so build it with `go -C cmd/runner`. Start the binary from the repository root so it reads the root `.env`; `go -C cmd/runner run` would start it inside `cmd/runner`. To join a tailnet locally, set the `ECHOPOINT_TAILSCALE_*` variables described in [tailnet](../technical/tailnet.md).

The default target is the development API; [.env.example](../../.env.example) and [config.go](../../internal/config/config.go) define the environment variables. Process environment values take precedence over `.env`. This startup claims real jobs; use a development organization. Ephemeral execution uses different inputs and authentication, documented in [ephemeral mode](../ephemeral-mode.md).

## Agent harness setup

Codex, OpenCode and Grok Build discover the local `AGENTS.md` natively. Claude Code uses the project-local [.claude/settings.json](../../.claude/settings.json) SessionStart hook to read that guide from the Git checkout root, including sessions started in a nested directory. Approve project trust on first use and reload the session after adding or updating hooks. Personal overrides stay in ignored `.claude/settings.local.json`; required project guidance does not depend on the shared workspace or globally installed skills.
