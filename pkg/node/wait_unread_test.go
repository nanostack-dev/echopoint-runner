package node_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func neverGroup() expectGroup {
	group := invitationGroup("Never deleted", "organization.invitation.deleted", "oinv_A")
	group.Min, group.Max = new(0), new(0)
	return group
}

// "This event must never arrive" holds only for a wait that looked. When the
// control plane never answers, the wait has seen nothing and must not pass.
func TestWaitExpect_NeverGroupFailsWhenNoPollWasAnswered(t *testing.T) {
	answers := map[string]http.HandlerFunc{
		"error": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"mute":  func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	}
	for name, answer := range answers {
		srv := httptest.NewServer(answer)
		t.Cleanup(srv.Close)
		t.Run("webhook "+name, func(t *testing.T) {
			res, err := runExpectWait(t, decodeExpectWait(t, 400, 0, []expectGroup{neverGroup()}), srv.URL, nil)
			require.Equal(t, "WEBHOOK_WAIT_EXPECTATIONS_FAILED", spi.ErrorCode(err))
			assert.False(t, res.Expectations[0].Passed)
			assert.Contains(t, res.Expectations[0].Problem, "no answer from Echopoint")
		})
		t.Run("email "+name, func(t *testing.T) {
			res, err := runEmailWait(t, emailWaitJSON(`{"timeout_ms":400,"expect":[{"name":"No reset","min":0,"max":0,`+
				`"assertions":[`+jsonPathCheck("$.subject", "contains", "Reset")+`]}]}`), srv.URL)
			require.Equal(t, "EMAIL_WAIT_EXPECTATIONS_FAILED", spi.ErrorCode(err))
			assert.False(t, res.Expectations[0].Passed)
		})
	}
}

// One answered poll among failures is enough to judge the group.
func TestWaitExpect_NeverGroupPassesOnceAPollWasAnswered(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls++; calls == 1 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = w.Write(webhookRequestsJSON())
	}))
	t.Cleanup(srv.Close)

	res, err := runExpectWait(t, decodeExpectWait(t, 900, 0, []expectGroup{neverGroup()}), srv.URL, nil)

	require.NoError(t, err)
	assert.True(t, res.Expectations[0].Passed)
}

func TestWaitExpect_NeverGroupFailsWhenItsRunStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(spi.WithJobToken(context.Background(), "tok"), 400*time.Millisecond)
	defer cancel()

	res, err := decodeExpectWait(t, 60_000, 0, []expectGroup{neverGroup()}).Execute(spi.ExecutionContext{
		Ctx:        ctx,
		FlowInputs: map[string]any{"webhook.requests_url": serveBatches(t, nil)},
	})

	require.Equal(t, "WEBHOOK_WAIT_EXPECTATIONS_FAILED", spi.ErrorCode(err))
	wait, ok := spi.As[*node.WebhookWaitExecutionResult](res)
	require.True(t, ok)
	assert.Equal(t, "the run stopped before the wait ended", wait.Expectations[0].Problem)
}
