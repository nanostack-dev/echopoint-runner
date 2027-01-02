package runner_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type finishedSteps struct {
	engine.NoopObserver

	mu      sync.Mutex
	results map[string]spi.AnyResult
}

func (o *finishedSteps) NodeFinished(evt engine.NodeFinishedEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.results == nil {
		o.results = make(map[string]spi.AnyResult)
	}
	o.results[evt.NodeID] = evt.Result
}

// A run stopped by its deadline or its lease reports the step it was in as
// failed, whatever the step's kind, with a code and a message. A step that
// passed instead could turn a run nobody finished green.
func TestStepOfEveryKindStoppedWithItsRunReportsAFailedResult(t *testing.T) {
	const body = `{"name":"body","version":"1.0","nodes":[
		{"id":"in","display_name":"in","type":"delay","data":{"duration":60000}}],"edges":[]}`
	const check = `,"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.x"},` +
		`"operator_type":"equals","operator_data":{"value":1}}]`
	kinds := map[string]string{
		"request":      `{"method":"GET","url":"http://127.0.0.1:1","timeout":60000}`,
		"sse":          `{"method":"GET","url":"http://127.0.0.1:1","timeout_ms":60000}`,
		"delay":        `{"duration":60000}`,
		"loop":         `{"items":[1,2],"body":` + body + `}`,
		"poll":         `{"interval_ms":10,"timeout_ms":60000,"body":` + body + `}` + check,
		"module":       `{"flow_id":"child"}`,
		"webhook_wait": `{"timeout_ms":60000}` + check,
		"bash":         `{"command":"sleep 60","timeout_ms":60000}`,
		"postgres":     `{"url":"postgres://u:p@127.0.0.1:1/db","statement":"SELECT 1"}`,
		"redis":        `{"url":"redis://127.0.0.1:1/0","command":"GET","args":["k"]}`,
		"run_tests":    `{"tags":["smoke"]}`,
	}
	for kind, data := range kinds {
		t.Run(kind, func(t *testing.T) {
			parsed, err := flow.ParseFromJSON([]byte(`{"name":"stopped","version":"1.0","edges":[],"nodes":[
				{"id":"step","display_name":"Step","type":"` + kind + `","data":` + data + `}]}`))
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			observer := &finishedSteps{}

			result, err := runner.Run(*parsed, nil,
				runner.WithContext(ctx),
				runner.WithObserver(observer),
				runner.WithBashEnabled(true),
				runner.WithReferencedFlows(flow.ReferencedFlowRegistry{
					"child": {FlowDefinition: json.RawMessage(body)},
				}),
			)

			require.Error(t, err)
			require.False(t, result.Success)
			step := observer.results["step"]
			require.NotNil(t, step)
			require.Error(t, step.GetError())
			encoded, err := json.Marshal(step)
			require.NoError(t, err)
			var wire struct {
				Code    string `json:"error_code"`
				Message string `json:"error_message"`
				Kind    string `json:"node_type"`
			}
			require.NoError(t, json.Unmarshal(encoded, &wire))
			assert.Equal(t, kind, wire.Kind)
			assert.NotEmpty(t, wire.Code)
			assert.NotEmpty(t, wire.Message)
		})
	}
}

// continue_on_error collects the failures of the items, not the end of the
// run: a run cut in the last iteration must not pass.
func TestLoopThatContinuesOnErrorFailsWhenItsRunStopsInTheLastIteration(t *testing.T) {
	parsed, err := flow.ParseFromJSON([]byte(`{"name":"stopped","version":"1.0","edges":[],"nodes":[{
		"id":"each","display_name":"Each","type":"loop","data":{"items":[1],"continue_on_error":true,"body":{
			"name":"body","version":"1.0","edges":[],"nodes":[
				{"id":"in","display_name":"in","type":"delay","data":{"duration":60000}}]}}}]}`))
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	result, err := runner.Run(*parsed, nil, runner.WithContext(ctx))

	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, result.Success)
}
