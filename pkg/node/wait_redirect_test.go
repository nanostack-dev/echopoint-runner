package node_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// The polls of the waits carry the job token.
func TestWaitsFollowARedirectOnlyWithinTheAPI(t *testing.T) {
	webhook := map[string]any{"id": "one", "method": http.MethodPost, "body": `{"event":"order.created"}`}
	for name, wait := range map[string]struct {
		definition []byte
		answer     []byte
	}{
		"webhook": {mkWebhookWaitJSON(t, 300, true), webhookRequestsJSON(webhook)},
		"webhook with expectations": {
			[]byte(`{"id":"w","type":"webhook_wait","data":{"timeout_ms":300,"expect":[{"name":"created","assertions":[
				{"extractor_type":"json_path","extractor_data":{"path":"$.event"},"operator_type":"equals",
				 "operator_data":{"value":"order.created"}}]}]}}`),
			webhookRequestsJSON(webhook),
		},
		"email": {emailWaitJSON(`{"timeout_ms":300}`), inboxJSON(email("one", "Hello"))},
	} {
		for _, leaves := range []bool{true, false} {
			t.Run(map[bool]string{true: "other host/", false: "same host/"}[leaves]+name, func(t *testing.T) {
				var tokens []string
				answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					tokens = append(tokens, r.Header.Get("X-Job-Token"))
					_, _ = w.Write(wait.answer)
				})
				other := httptest.NewServer(answer)
				t.Cleanup(other.Close)
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.URL.Path == "/moved":
						answer(w, r)
					case leaves:
						http.Redirect(w, r, other.URL+"/moved", http.StatusFound)
					default:
						http.Redirect(w, r, "/moved", http.StatusFound)
					}
				}))
				t.Cleanup(api.Close)
				step, err := node.UnmarshalNode(wait.definition)
				require.NoError(t, err)

				_, err = step.Execute(spi.ExecutionContext{
					Ctx: spi.WithJobToken(context.Background(), "made-up-token"),
					FlowInputs: map[string]any{
						"webhook.requests_url": api.URL + "/requests", "inbox.messages_url": api.URL + "/messages",
					},
				})

				if leaves {
					require.Error(t, err)
					assert.Empty(t, tokens, "the other host must not hear of the call")
					return
				}
				require.NoError(t, err)
				assert.Contains(t, tokens, "made-up-token")
			})
		}
	}
}
