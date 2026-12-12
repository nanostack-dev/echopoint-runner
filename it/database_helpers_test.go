package it_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// databaseURLInput is the secret flow input Echopoint fills a connection into.
const databaseURLInput = "DATABASE_MAIN_URL"

// reportRecorder keeps what a progress transport would ship to the control
// plane, after the runner masked it.
type reportRecorder struct {
	engine.NoopObserver

	nodeResults []spi.AnyResult
	flowResult  *spi.FlowExecutionResult
}

func (o *reportRecorder) NodeFinished(evt engine.NodeFinishedEvent) {
	o.nodeResults = append(o.nodeResults, evt.Result)
}

func (o *reportRecorder) FlowFinished(evt engine.FlowFinishedEvent) {
	o.flowResult = evt.Result
}

// databaseRun is one flow run through runner.Run, the path the engine's results
// take to be reported.
type databaseRun struct {
	result   *spi.FlowExecutionResult
	recorder *reportRecorder
	elapsed  time.Duration
}

// runDatabaseFlow runs nodes in sequence, with the URL input secret.
func runDatabaseFlow(t *testing.T, databaseURL string, nodes ...map[string]any) databaseRun {
	t.Helper()
	edges := make([]map[string]any, 0, len(nodes))
	for i := 1; i < len(nodes); i++ {
		edges = append(edges, map[string]any{
			"id": fmt.Sprintf("e%d", i), "source": nodes[i-1]["id"], "target": nodes[i]["id"], "type": "success",
		})
	}
	definition, err := json.Marshal(map[string]any{
		"name": "database", "nodes": nodes, "edges": edges,
		"initialInputs": map[string]any{databaseURLInput: "set at launch"},
	})
	require.NoError(t, err)
	parsed, err := flow.ParseFromJSON(definition)
	require.NoError(t, err)

	recorder := &reportRecorder{}
	started := time.Now()
	result, runErr := runner.Run(*parsed, map[string]any{databaseURLInput: databaseURL},
		runner.WithObserver(recorder),
		runner.WithSecretInputKeys([]string{databaseURLInput}),
	)
	elapsed := time.Since(started)
	require.NotNil(t, result, "run error: %v", runErr)
	return databaseRun{result: result, recorder: recorder, elapsed: elapsed}
}

// node returns the reported result of a node, as the control plane reads it.
func (r databaseRun) node(t *testing.T, id string) map[string]any {
	t.Helper()
	nodeResult, found := r.result.ExecutionResults[id]
	require.True(t, found, "no result for node %s", id)
	encoded, err := json.Marshal(nodeResult)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	return decoded
}

// reported is everything the run reported, serialized.
func (r databaseRun) reported(t *testing.T) string {
	t.Helper()
	var all strings.Builder
	for _, value := range []any{r.result, r.recorder.flowResult, r.recorder.nodeResults} {
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		all.Write(encoded)
	}
	if r.result.ErrorMsg != nil {
		all.WriteString(*r.result.ErrorMsg)
	}
	return all.String()
}

func (r databaseRun) errorCode(t *testing.T, id string) string {
	t.Helper()
	code, _ := r.node(t, id)["error_code"].(string)
	return code
}

// databaseNode builds a node of kind with data, plus assertions and outputs.
func databaseNode(id, kind string, data map[string]any, extra ...map[string]any) map[string]any {
	node := map[string]any{
		"id": id, "type": kind, "data": data,
		"assertions": []any{}, "outputs": []any{},
	}
	for _, more := range extra {
		maps.Copy(node, more)
	}
	return node
}

func pathAssertion(path string, value any) map[string]any {
	return map[string]any{
		"extractor_type": "json_path", "extractor_data": map[string]any{"path": path},
		"operator_type": "equals", "operator_data": map[string]any{"value": value},
	}
}

func pathOutput(name, path string) map[string]any {
	return map[string]any{"name": name, "extractor": map[string]any{"type": "json_path", "path": path}}
}

func assertions(list ...map[string]any) map[string]any {
	items := make([]any, len(list))
	for i, item := range list {
		items[i] = item
	}
	return map[string]any{"assertions": items}
}

func outputs(list ...map[string]any) map[string]any {
	items := make([]any, len(list))
	for i, item := range list {
		items[i] = item
	}
	return map[string]any{"outputs": items}
}

// uniqueName returns a table name or key prefix no other run uses.
func uniqueName() string {
	return "echopoint_runner_it_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
}
