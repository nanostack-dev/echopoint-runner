package engine_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/edge"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An always step that reads an output its producer never declares cannot run,
// whatever the producer returns. It is not executed, and the run is not green.
func TestAlwaysStepFailsOnAnOutputItsProducerNeverDeclares(t *testing.T) {
	create := newDataContractMockNode("create", nil, []string{"id"})
	create.outputs["id"] = "r1"
	cleanup := newDataContractMockNode("cleanup", []string{"absent", "create.id", "create.resourceId"}, nil)
	cleanup.runWhen = spi.RunWhenAlways
	after := newDataContractMockNode("after", []string{"create.id"}, nil)
	after.runWhen = spi.RunWhenAlways

	result, err := executeAlwaysFlow(t, nil, []node.AnyNode{create, cleanup, after}, []edge.Edge{
		successEdge("create", "cleanup"), successEdge("cleanup", "after"),
	})

	require.EqualError(t, err,
		`Step "cleanup" needs {{create.resourceId}}, but step "create" gave no output "resourceId"`)
	assert.False(t, result.Success)
	assertFailedOnMissingInput(t, result, "cleanup")
	assert.Nil(t, cleanup.executedAt, "a step without its value is never executed")
	assert.NotNil(t, after.executedAt, "later cleanup still runs")
}

// The step before cleanup failed, but not the one it misreads: cleanup fails
// too, and the run keeps its first error.
func TestAlwaysStepAfterAnUnrelatedFailureFailsOnAnUndeclaredOutput(t *testing.T) {
	create := newDataContractMockNode("create", nil, []string{"id"})
	create.outputs["id"] = "r1"
	broken := newDataContractMockNode("broken", nil, nil)
	broken.shouldError = true
	cleanup := newDataContractMockNode("cleanup", []string{"create.resourceId"}, nil)
	cleanup.runWhen = spi.RunWhenAlways

	result, err := executeAlwaysFlow(t, nil, []node.AnyNode{create, broken, cleanup}, []edge.Edge{
		successEdge("create", "broken"), successEdge("broken", "cleanup"),
	})

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "resourceId", "the first failure stays the reason of the run")
	assertFailedOnMissingInput(t, result, "cleanup")
	assert.Nil(t, cleanup.executedAt)
}

// Nothing to clean up is not a mistake: the step is skipped and the run is green.
func TestAlwaysStepStaysSkippedWhenItsValueIsOnlyEmptyThisTime(t *testing.T) {
	const list = `{"id": "list", "type": "set_variable", "data": {"variables": {"items": []}}}`
	const loop = `{"id": "loop", "type": "loop", "data": {"items": "{{list.items}}",
		"body": {"nodes": [{"id": "pick", "type": "delay", "data": {"duration": 1}}], "edges": []}}}`
	cases := map[string]struct {
		nodes, edges, reads string
		inputs              map[string]any
	}{
		"the first item of an empty list": {
			nodes: list, edges: `{"id": "e1", "source": "list", "target": "cleanup"}`, reads: "list.items.0.id",
		},
		"the first result of a loop without items": {
			nodes: list + "," + loop, reads: "loop.results.0.id",
			edges: `{"id": "e1", "source": "list", "target": "loop"},
				{"id": "e2", "source": "loop", "target": "cleanup"}`,
		},
		"a field the run input does not have": {
			nodes: list, edges: `{"id": "e1", "source": "list", "target": "cleanup"}`, reads: "item.lock",
			inputs: map[string]any{"item": map[string]any{"id": "a"}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name": "f", "version": "1.0", "nodes": [`+tc.nodes+`,
				{"id": "cleanup", "type": "set_variable", "run_when": "always",
					"data": {"variables": {"gone": "{{`+tc.reads+`}}"}}}],
				"edges": [`+tc.edges+`]}`), flow.ParseOptions{AllowUnknownInitialInputs: true})
			require.NoError(t, err)

			result, err := executeAlwaysFlow(t, tc.inputs, parsed.Nodes, parsed.Edges)

			require.NoError(t, err)
			assert.True(t, result.Success)
			cleanup := spi.MustAs[*node.SetVariableExecutionResult](result.ExecutionResults["cleanup"])
			require.NotNil(t, cleanup.SkipReason)
			assert.Equal(t, "missing_inputs", *cleanup.SkipReason)
			assert.Equal(t, []string{tc.reads}, cleanup.MissingInputs)
		})
	}
}

// A cleanup with nothing to undo, because the step that creates it failed or
// was skipped, stays skipped, even for an output that step never declares.
func TestAlwaysStepStaysSkippedWhenAFailureExplainsItsMissingValue(t *testing.T) {
	broken := newDataContractMockNode("broken", nil, []string{"id"})
	broken.shouldError = true
	skipped := newDataContractMockNode("skipped", []string{"broken.id"}, []string{"id"})
	afterFailed := newDataContractMockNode("after-failed", []string{"broken.typo"}, nil)
	afterFailed.runWhen = spi.RunWhenAlways
	afterSkipped := newDataContractMockNode("after-skipped", []string{"skipped.typo"}, nil)
	afterSkipped.runWhen = spi.RunWhenAlways

	result, err := executeAlwaysFlow(t, nil, []node.AnyNode{broken, skipped, afterFailed, afterSkipped}, []edge.Edge{
		successEdge("broken", "skipped"),
		successEdge("broken", "after-failed"),
		successEdge("skipped", "after-skipped"),
	})

	require.Error(t, err)
	for id, reason := range map[string]string{
		"after-failed": "dependency_failed", "after-skipped": "dependency_skipped",
	} {
		cleanup := spi.MustAs[*node.RequestExecutionResult](result.ExecutionResults[id])
		require.NoError(t, cleanup.GetError(), id)
		require.NotNil(t, cleanup.SkipReason, id)
		assert.Equal(t, reason, *cleanup.SkipReason, id)
	}
}

func assertFailedOnMissingInput(t *testing.T, result *spi.FlowExecutionResult, nodeID string) {
	t.Helper()
	failed := spi.MustAs[*node.RequestExecutionResult](result.ExecutionResults[nodeID])
	require.NotNil(t, failed.ErrorCode)
	assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", *failed.ErrorCode)
	assert.Nil(t, failed.SkipReason)
}

func executeAlwaysFlow(
	t *testing.T, inputs map[string]any, nodes []node.AnyNode, edges []edge.Edge,
) (*spi.FlowExecutionResult, error) {
	t.Helper()
	flowEngine, err := engine.NewFlowEngine(flow.Flow{
		Name: "always", Version: "1.0", Nodes: nodes, Edges: edges,
	}, &engine.Options{})
	require.NoError(t, err)
	return flowEngine.Execute(inputs)
}
