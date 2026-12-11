# Tailscale tailnet on a self-hosted runner

A self-hosted runner can join the operator's Tailscale tailnet. Flow steps then reach private targets that only the tailnet can see: tailnet devices by IP or MagicDNS name, and hosts behind subnet routers. No sidecar, root or TUN device is needed: the runner embeds a userspace Tailscale client ([tsnet](https://pkg.go.dev/tailscale.com/tsnet)).

Only the long-lived runner (`echopoint-runner` / `serve`) joins. Cloud jobs and `ephemeral` runs never do.

## One device, kept across restarts

The runner registers once as a normal (non-ephemeral) device and saves its identity in a state directory. Every later start reuses that device, so restarts and redeploys do not add devices to the tailnet or count again against its device quota. The auth key is read only at the first registration; after that the state directory is enough.

Keep the state directory on a volume. If it is lost, the next start registers a new device, and the old one stays in the admin console until it is removed.

## Configuration

| Variable | Default | Meaning |
| --- | --- | --- |
| `ECHOPOINT_TAILSCALE_STATE_DIR` | unset | Directory that keeps the device identity. Setting it turns the tailnet on. Must be writable; the runner checks at start. |
| `ECHOPOINT_TAILSCALE_AUTH_KEY` | unset | Auth key for the first registration. Refused without `ECHOPOINT_TAILSCALE_STATE_DIR`, since every restart would then register a new device. |
| `ECHOPOINT_TAILSCALE_HOSTNAME` | `echopoint-runner` | Device name in the tailnet. Tailscale adds a suffix if the name is taken. |
| `ECHOPOINT_TAILSCALE_CONTROL_URL` | Tailscale's | Coordination server, for example a Headscale URL. |
| `ECHOPOINT_TAILSCALE_ACCEPT_ROUTES` | `true` | Use subnet routes that other devices advertise. |

Use a **non-ephemeral, pre-approved, tagged** auth key (for example `tag:echopoint-runner`). A tagged device has key expiry turned off, and tailnet ACLs can limit it to the hosts flows should reach. A device registered with a user-owned key expires with that user's key and then needs a new auth key.

The container image creates `/var/lib/echopoint-runner/tailscale`, owned by the runner user, for a volume:

```sh
docker run -d --name echopoint-runner \
  -e ECHOPOINT_ORGANIZATION_ID=... -e ECHOPOINT_RUNNER_API_KEY=... -e ECHOPOINT_RUNNER_ID=... \
  -e ECHOPOINT_TAILSCALE_STATE_DIR=/var/lib/echopoint-runner/tailscale \
  -e ECHOPOINT_TAILSCALE_AUTH_KEY=tskey-auth-... \
  -v echopoint-tailscale:/var/lib/echopoint-runner/tailscale \
  ghcr.io/nanostack-dev/echopoint-runner:<tag>
```

The auth key can be removed from the environment once the first start logs `joined tailnet`.

## Behavior

- The runner joins before it claims any job, and waits up to 2 minutes for the device to run. If the device cannot run (no auth key and no stored device, an invalid key, or an expired device key), the runner logs `failed to join tailnet` and exits 1 instead of claiming jobs it could not serve.
- Request, SSE, Postgres and Redis steps dial through the device ([`netdial`](../../pkg/netdial/netdial.go)): tailnet IPs, MagicDNS names and accepted subnet routes go over the tailnet, and every other address goes out on the host network as before. Control-plane calls, including webhook-wait and email-wait polls, always use the host network.
- tsnet reconnects by itself. The runner logs `tailnet connection lost` at warn when the device leaves the running state, and `tailnet connection restored` when it returns. Steps to private targets fail while it is down.
- On shutdown the device goes offline but stays registered.
- Tailscale's own logs go to the runner log at debug (status messages at info). They are never uploaded to log.tailscale.com, and the auth key is never logged.
- `HTTP_PROXY`/`HTTPS_PROXY` still apply to request steps; list tailnet hosts in `NO_PROXY` when a proxy is set.

## Build layout

The Tailscale client is a large dependency. Echopoint, its cloud worker and the CLI import this module, and minimal version selection would push Tailscale's dependency versions onto them. So `cmd/runner` is its own Go module ([go.mod](../../cmd/runner/go.mod)) that replaces the runner module with this checkout; the root `go.mod` does not require `tailscale.com`. The binary is about 20 MB larger than without the client.

## Tests

- [`cmd/runner/internal/tailnet`](../../cmd/runner/internal/tailnet/tailnet_test.go) joins a real tailnet run in-process (Tailscale's test control server and DERP relay): it reaches a private device by IP and by MagicDNS name, reaches a host-network address, restarts from the state directory alone and checks that the same device returns with no new registration, and checks that the auth key never reaches the logs.
- [`pkg/node/netdial_test.go`](../../pkg/node/netdial_test.go) checks that request and database steps dial through the installed dialer and that control-plane calls do not.

```sh
cd cmd/runner && go test -race ./...
```
