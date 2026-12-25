# Troubleshooting

| Symptom | Verified cause and repair | Verification |
| --- | --- | --- |
| Integration setup fails before tests | `it/shared/test_setup.go` starts WireMock with Testcontainers. Start an accessible Docker daemon and retry. | `go test ./it` reaches and runs the integration assertions. |
| Node configuration appears absent | Node JSON uses snake_case; unknown fields are not rejected. Compare the data to the consumer's `*NodeData` contract and correct the key. | A focused decode/execution regression observes the intended field. |
| A consumer still runs old engine behavior | Echopoint and CLI pin the library in their own `go.mod`; releasing this repository does not update them. Follow the consumer upgrade in the publication runbook. | The consumer's module version and its execution tests match the release. |
| Local startup reports a required variable | `config.Load` requires organization ID, runner API key and runner ID. Supply the missing value through environment or untracked `.env`. | `serve` starts against the intended organization and target without a configuration error. |
| A webhook or email wait fails `timed out before the <settle_ms>ms settle window ended` although its event arrived | Through v0.138.0, one hung poll to the control plane (an ingress connection dropped mid-request) held the wait until `timeout_ms`; on 2026-12-16 the gate flow *Runner egress* failed so on Echopoint dev. Each poll is now bounded to a quarter of `timeout_ms` (1 to 5 s) and retried. A remaining failure of this kind means the control plane did not answer for the rest of the wait: check its health, not the flow. | `TestWebhookWaitExpect_HungPollInsideSettleIsRetried`, `TestWebhookWaitNode_HungPollIsRetried` and `TestEmailWaitNode_HungPollIsRetried` hang one poll and pass. |

Record new recurring issues only after establishing the cause and successful verification. Keep tokens and event payloads out of examples.
