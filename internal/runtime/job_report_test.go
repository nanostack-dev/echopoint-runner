//nolint:testpackage // white-box: drives the unexported job executor
package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type reportedEvent struct {
	Sequence int64          `json:"sequence"`
	Type     string         `json:"type"`
	Payload  map[string]any `json:"payload"`
}

// jobReport is what the control plane received for one Job.
type jobReport struct {
	mu         sync.Mutex
	events     []reportedEvent
	completion map[string]any
}

func (r *jobReport) node(eventType, nodeID string) map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, event := range r.events {
		if event.Type == eventType && event.Payload["nodeId"] == nodeID {
			return event.Payload
		}
	}
	return nil
}

// runReportedJob runs one Job against a control plane that accepts everything
// and returns what the runner reported to it.
func runReportedJob(t *testing.T, definition string, inputs map[string]any) *jobReport {
	t.Helper()
	report := &jobReport{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		report.mu.Lock()
		defer report.mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/events"):
			var body struct {
				Events []reportedEvent `json:"events"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			report.events = append(report.events, body.Events...)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"last_accepted_sequence": body.Events[len(body.Events)-1].Sequence,
			})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			_ = json.NewDecoder(r.Body).Decode(&report.completion)
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(server.Close)

	r := newRuntime(testConfig(server.URL), controlplane.NewRunnerClient(controlplane.Config{BaseURL: server.URL}))
	active := &activeJob{job: &controlplane.ClaimedJob{
		JobID:          uuid.New(),
		ExecutionID:    uuid.New(),
		FlowDefinition: json.RawMessage(definition),
		Inputs:         inputs,
	}}
	r.storeActiveJob(active)
	_, err := r.executeClaimedJob(context.Background(), active)
	require.NoError(t, err)
	return report
}

// The API stores a step's result from its terminal event: without the result
// or its error code, the step has none (NODE_RESULT_NOT_FOUND).
func TestJobReportsAStepThatFailsOnAMissingInput(t *testing.T) {
	report := runReportedJob(t, `{
		"name": "launched by hand", "version": "1.0", "edges": [],
		"nodes": [{
			"id": "health", "display_name": "Health", "type": "request",
			"data": {"method": "GET", "url": "http://127.0.0.1:1/{{ghpush.ref}}", "timeout": 1000}
		}]
	}`, map[string]any{"ghpush": map[string]any{}})

	const message = `Step "Health" needs {{ghpush.ref}}, but the run input "ghpush" has no "ref"`
	require.NotNil(t, report.node("node.started", "health"))
	failed := report.node("node.failed", "health")
	require.NotNil(t, failed)
	assert.Equal(t, message, failed["error"])
	result, ok := failed["result"].(map[string]any)
	require.True(t, ok, "the event carries the step's result")
	assert.Equal(t, "request", result["node_type"])
	assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", result["error_code"])
	assert.Equal(t, message, result["error_message"])

	assert.Equal(t, "failed", report.completion["status"])
	assert.Equal(t, message, report.completion["error_message"])
}
