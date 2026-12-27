package runner_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A step that fails inside a loop, a poll or a module fails the step that
// holds it, after the body's own failure handler and cleanup ran. A failure of
// the handler itself does not take the cleanup's turn.
func TestFailureInsideABodyRunsItsCleanupThenFailsTheRun(t *testing.T) {
	var (
		mu    sync.Mutex
		calls []string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, r.URL.Path)
		if r.URL.Path != "/cleanup" {
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(server.Close)
	step := func(id, runWhen string) string {
		return `{"id":"` + id + `","display_name":"` + id + `","type":"request","run_when":"` + runWhen + `",
			"data":{"method":"POST","url":"` + server.URL + `/` + id + `","timeout":2000},
			"assertions":[{"extractor_type":"status_code","extractor_data":{},
				"operator_type":"equals","operator_data":{"value":200}}]}`
	}
	body := `{"name":"body","version":"1.0","nodes":[` + step(
		"work",
		"on_success",
	) + `,` + step(
		"undo",
		"always",
	) + `,` +
		step(
			"cleanup",
			"always",
		) + `],"edges":[
			{"id":"e1","source":"work","target":"undo","type":"failure"},
			{"id":"e2","source":"undo","target":"cleanup","type":"success"}]}`
	holders := map[string]string{
		"loop": `{"items":[1],"body":` + body + `}`,
		"poll": `{"interval_ms":1,"max_attempts":3,"body":` + body + `},"assertions":[{"extractor_type":"json_path",
			"extractor_data":{"path":"$"},"operator_type":"not_empty","operator_data":{}}]`,
		"module": `{"flow_id":"child"}`,
	}
	codes := map[string]string{"loop": "LOOP_FAILED", "poll": "POLL_BODY_FAILED", "module": "MODULE_FAILED"}
	for kind, data := range holders {
		t.Run(kind, func(t *testing.T) {
			mu.Lock()
			calls = nil
			mu.Unlock()
			// The brace that closes data sits before the poll's assertions.
			parsed, err := flow.ParseFromJSON([]byte(`{"name":"holder","version":"1.0","edges":[],"nodes":[
				{"id":"hold","display_name":"Hold","type":"` + kind + `","data":` + data + `}]}`))
			require.NoError(t, err)
			observer := &finishedSteps{}

			result, err := runner.Run(
				*parsed,
				nil,
				runner.WithObserver(observer),
				runner.WithReferencedFlows(
					flow.ReferencedFlowRegistry{"child": {FlowDefinition: json.RawMessage(body)}},
				),
			)

			require.Error(t, err)
			require.False(t, result.Success)
			assert.Equal(
				t,
				"ASSERTION_FAILED",
				spi.ErrorCode(err),
				"the run keeps the first failure, not the handler's",
			)
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{"/work", "/undo", "/cleanup"}, calls)
			encoded, err := json.Marshal(observer.results["hold"])
			require.NoError(t, err)
			var wire struct {
				Code string `json:"error_code"`
			}
			require.NoError(t, json.Unmarshal(encoded, &wire))
			assert.Equal(t, codes[kind], wire.Code)
		})
	}
}
