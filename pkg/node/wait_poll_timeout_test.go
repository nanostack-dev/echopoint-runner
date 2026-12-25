package node_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// A poll that hangs stands for an ingress connection dropped mid-request: on
// 2026-12-16 one Echopoint dev poll hung for 17 s and a gate flow's webhook wait,
// whose event had already arrived, failed "timed out before the 3000ms settle
// window ended". Each test hangs one poll and answers every other one. A 4 s
// wait bounds each poll to 1 s (a quarter, at least 1 s), so the hung poll costs
// 1 s and the wait passes well before its timeout.

// serveWithHangingPoll answers poll hang (1-based) only when the client gives
// up, and every other poll with answer().
func serveWithHangingPoll(t *testing.T, hang int32, answer func(call int32) []byte) (string, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call == hang {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(answer(call))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, &calls
}

func TestWebhookWaitExpect_HungPollInsideSettleIsRetried(t *testing.T) {
	accepted := event("req-1", "organization.invitation.accepted", "oinv_A")
	url, calls := serveWithHangingPoll(t, 2, func(int32) []byte { return webhookRequestsJSON(accepted) })
	group := invitationGroup("Accepted once", "organization.invitation.accepted", "{{invite-a.id}}")
	group.Max = new(1)
	wait := decodeExpectWait(t, 4000, 500, []expectGroup{group})

	res, err := runExpectWait(t, wait, url, inviteOutputs)

	require.NoError(t, err, "outcomes=%+v", res.Expectations)
	assert.True(t, res.Expectations[0].Passed)
	assert.GreaterOrEqual(t, calls.Load(), int32(3), "the hung poll was followed by another")
	assert.Less(t, res.DurationMs, int64(3000), "the wait did not sit on the hung poll until its timeout")
}

func TestWebhookWaitNode_HungPollIsRetried(t *testing.T) {
	url, _ := serveWithHangingPoll(t, 1, func(int32) []byte {
		return webhookRequestsJSON(capturedRequest("req-1", `{"event":"order.created"}`))
	})
	wait := decodeWebhookWait(t, mkWebhookWaitJSON(t, 4000, true))

	res, err := wait.Execute(spi.ExecutionContext{
		Ctx:        spi.WithJobToken(context.Background(), "tok"),
		FlowInputs: map[string]any{"webhook.requests_url": url},
	})

	require.NoError(t, err)
	waitRes, ok := spi.As[*node.WebhookWaitExecutionResult](res)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "req-1", waitRes.Outputs["id"])
	assert.Less(t, waitRes.DurationMs, int64(3000))
}

func TestEmailWaitNode_HungPollIsRetried(t *testing.T) {
	url, _ := serveWithHangingPoll(t, 1, func(int32) []byte {
		return inboxJSON(email("msg-1", "Verify your email").with("text", "Your code is 482913."))
	})

	res, err := runEmailWait(t, emailWaitJSON(`{"timeout_ms":4000}`,
		jsonPathCheck("$.subject", "contains", "Verify")), url)

	require.NoError(t, err)
	assert.Equal(t, "msg-1", res.Outputs["id"])
	assert.Less(t, res.DurationMs, int64(3000))
}
