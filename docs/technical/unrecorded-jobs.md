# Unrecorded jobs

An unrecorded run leaves nothing in Echopoint: the CLI launches it with `record` false, runs it on the computer of the developer and shows the result there. [`pkg/jobrunner`](../../pkg/jobrunner/jobrunner.go) runs the Job of such a run with `Config.Unrecorded`. The self-hosted runner never gets one.

What the control plane hears of it:

| Call | When |
| --- | --- |
| `POST /runner/jobs/heartbeat` | while the flow runs, as for every Job, so that the lease, webhooks and emails work. It goes on after a cancel, until the flow has stopped |
| `POST /runner/jobs/{id}/discard` | once at the end, also after a cancel, a timeout, a lost lease or a definition that does not parse |

**When Echopoint ends the run.** Echopoint deletes an unrecorded run that it ends, for example after a suspension, a deletion, a timeout or a lost lease. The next heartbeat then answers 404 with an API code, or 401. This counts as a rejection, as for every run with a Job token: the flow stops and `Run` returns an error. A 404 without an API code is from the edge proxy and stays a passing failure.

There are no progress events, no completion and no video upload; Echopoint refuses them for such a run. The [waits](webhook-wait.md) still read their requests and emails with the token of the Job.

**Discard.** Echopoint deletes the run with its job, webhook, inbox and inputs. The call has 15 seconds of its own, retries included, and does not end with the context of the run. A 404 with an API code means that the run is gone already, which is fine. Any other failure is in `Result.DiscardError` and does not change the result of the test: Echopoint deletes the run when its lease is over. `Client.Discard` ends a Job that the caller claimed and does not run.

**Videos.** `Config.Videos` is the place for the videos of browser nodes, a `node.BrowserVideos`. Without one, nothing is recorded.

**Downloads.** `Config.Downloads` is the place for the files that their pages download, a [`node.BrowserDownloads`](browser-node.md#downloads). Without one, the content is dropped.

**Values of the caller.** `Job.ReplaceInputs(values, secret)` puts the caller's values in place of those of the claim. A referenced flow can have a value of its own for a name, which wins over the value of its caller ([`module_node.go`](../../pkg/node/module_node.go)), so the replacement goes there too: else a run that looks local would call the environment. An input binding of a module step still wins, because the flow itself sets it. A name is secret, and [masked](secret-redaction.md) in the result, when the caller says so or when the claim calls it secret in the flow or in any referenced flow. The value of a secret name goes in as text, `48291734` as `"48291734"`: the environment gives text too, and a JSON number is not masked. A secret of the claim that was replaced stays masked, because another value, or the answer of a server, can still hold it.
