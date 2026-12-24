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

// An always step whose value nobody gave, though every step before it passed,
// did not clean up. The run must not end green.
func TestAlwaysStepFailsWhenNoFailureExplainsItsMissingValue(t *testing.T) {
	cases := map[string]struct {
		reads   string
		message string
	}{
		"the step before gave no such output": {
			reads:   "create.resourceId",
			message: `Step "cleanup" needs {{create.resourceId}}, but step "create" gave no output "resourceId"`,
		},
		"the run has no such input": {
			reads:   "region",
			message: `Step "cleanup" needs {{region}}, but the run has no input "region"`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			create := newDataContractMockNode("create", nil, []string{"status"})
			create.outputs["status"] = "ok"
			cleanup := newDataContractMockNode("cleanup", []string{tc.reads}, nil)
			cleanup.runWhen = spi.RunWhenAlways
			after := newDataContractMockNode("after", nil, nil)
			after.runWhen = spi.RunWhenAlways

			result, err := executeAlwaysFlow(t, []node.AnyNode{create, cleanup, after}, []edge.Edge{
				successEdge("create", "cleanup"), successEdge("cleanup", "after"),
			})

			require.EqualError(t, err, tc.message)
			assert.False(t, result.Success)
			failed := result.ExecutionResults["cleanup"].(*node.RequestExecutionResult)
			require.NotNil(t, failed.ErrorCode)
			assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", *failed.ErrorCode)
			assert.Nil(t, failed.SkipReason)
			assert.Nil(t, cleanup.executedAt)
			assert.NotNil(t, after.executedAt, "later cleanup still runs")
		})
	}
}

// A blocked always step (its predecessor failed) that also reads a value no
// failure explains fails with that value, and the run keeps its first error.
func TestAlwaysStepAfterAFailureFailsOnAnUnrelatedMissingValue(t *testing.T) {
	broken := newDataContractMockNode("broken", nil, nil)
	broken.shouldError = true
	cleanup := newDataContractMockNode("cleanup", []string{"region"}, nil)
	cleanup.runWhen = spi.RunWhenAlways

	result, err := executeAlwaysFlow(t, []node.AnyNode{broken, cleanup}, []edge.Edge{
		successEdge("broken", "cleanup"),
	})

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "region", "the first failure stays the reason of the run")
	failed := result.ExecutionResults["cleanup"].(*node.RequestExecutionResult)
	require.NotNil(t, failed.ErrorCode)
	assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", *failed.ErrorCode)
}

// A cleanup with nothing to undo, because the step that creates it failed or
// was skipped, stays skipped.
func TestAlwaysStepStaysSkippedWhenAFailureExplainsItsMissingValue(t *testing.T) {
	broken := newDataContractMockNode("broken", nil, []string{"id"})
	broken.shouldError = true
	skipped := newDataContractMockNode("skipped", []string{"broken.id"}, []string{"id"})
	afterFailed := newDataContractMockNode("after-failed", []string{"broken.id"}, nil)
	afterFailed.runWhen = spi.RunWhenAlways
	afterSkipped := newDataContractMockNode("after-skipped", []string{"skipped.id"}, nil)
	afterSkipped.runWhen = spi.RunWhenAlways

	result, err := executeAlwaysFlow(t, []node.AnyNode{broken, skipped, afterFailed, afterSkipped}, []edge.Edge{
		successEdge("broken", "skipped"),
		successEdge("broken", "after-failed"),
		successEdge("skipped", "after-skipped"),
	})

	require.Error(t, err)
	for id, reason := range map[string]string{
		"after-failed": "dependency_failed", "after-skipped": "dependency_skipped",
	} {
		cleanup := result.ExecutionResults[id].(*node.RequestExecutionResult)
		require.NoError(t, cleanup.GetError(), id)
		require.NotNil(t, cleanup.SkipReason, id)
		assert.Equal(t, reason, *cleanup.SkipReason, id)
	}
}

func executeAlwaysFlow(t *testing.T, nodes []node.AnyNode, edges []edge.Edge) (*spi.FlowExecutionResult, error) {
	t.Helper()
	flowEngine, err := engine.NewFlowEngine(flow.Flow{
		Name: "always", Version: "1.0", Nodes: nodes, Edges: edges,
	}, &engine.Options{})
	require.NoError(t, err)
	return flowEngine.Execute(map[string]any{})
}
