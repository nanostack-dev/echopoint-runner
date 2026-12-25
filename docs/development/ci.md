# CI: how `go.yml` stays fast

[`go.yml`](../../.github/workflows/go.yml) checks every pull request that touches Go, and every such push to `main`. On `main` it then pushes the image and asks infra to deploy it.

## Layout

| Job | What it runs |
| --- | --- |
| Lint echopoint-runner | golangci-lint on the root module, `pkg/flowdsl` and `contracttest` |
| Lint runner binary | golangci-lint on `cmd/runner` |
| Test echopoint-runner | root tests (with containers), the claim against the prod API's spec, `pkg/flowdsl` tests |
| Test runner binary | `cmd/runner` tests with `-race` |
| Build runner binary | the image's `linux/amd64` binary |
| Build and Push Container Image | `main` only, after all five jobs above pass |

## Times

Measured 2026-12-25 on hosted runners. Before is the median of 61 pull request runs over 30 days.

| Run | Wall time |
| --- | --- |
| Before (lint, then tests, no cache) | 436 s |
| No cache at all | 155 s |
| `pkg/spi` changed (20 packages import it), dependencies cached | 48 s |
| Nothing changed | 50 s |

The `it` package sets the floor: it starts WireMock, Postgres, Redis and Valkey, so Test echopoint-runner takes about 45 s.

## Why it is built this way

- **Jobs run side by side.** The race-enabled `cmd/runner` tests take 4 s to run, but took 150 s because they compiled Tailscale and the standard library with `-race` from nothing.
- **Each job has its own cache** of modules, Go's build cache and golangci-lint's cache ([`go-cache-restore`](../../.github/actions/go-cache-restore/action.yml), [`go-cache-save`](../../.github/actions/go-cache-save/action.yml)). The key is the hash of every `go.mod` and `go.sum`: `main` saves one set per dependency change, about 2.4 GB with the release cache, of the 10 GB GitHub keeps per repository. A pull request saves only when nothing matched. This repository's own packages compile on every run, which costs seconds.
- **`-count=1` on every test run.** A restored build cache also holds test results, and Go would replay a pass.
- **The restore step resets `trim.txt`.** Go deletes cache entries unused for 5 days when its last cleanup is over a day old. In an older restored cache that is everything the first `go` command did not touch.
- **`ubuntu-24.04-arm`** runners are free for public repositories and compile faster: a cold release build took 208 s against 332 s on x64. Go builds the same bytes on both (checked with `-trimpath` on the `linux/amd64` binary).
- **The image packages a binary compiled in the workflow.** `build-contexts: builder=…` takes the place of the Dockerfile's `builder` stage, so `docker build .` still builds from source on a laptop. A second image can take the same artifact. CI does not build that stage: after changing it, run `docker build .` yourself.

## Changing it

- A new job that compiles something different needs its own cache name.
- To drop all caches, raise `go-v1` in both keys of `go-cache-restore`.
- To measure a code change, push a temporary commit that adds an exported function to `pkg/spi`, read the job times and revert it. A rerun of the same commit only shows the floor.
