package engine_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/edge"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// brokenNode ends its execution the way execute says.
type brokenNode struct {
	*DataContractMockNode

	execute func() (spi.AnyResult, error)
}

func (n *brokenNode) Execute(spi.ExecutionContext) (spi.AnyResult, error) { return n.execute() }

func runBrokenStep(t *testing.T, execute func() (spi.AnyResult, error)) (*spi.FlowExecutionResult, *nodeEvents) {
	t.Helper()
	broken := &brokenNode{DataContractMockNode: newDataContractMockNode("broken", nil, nil), execute: execute}
	sibling := newDataContractMockNode("sibling", nil, nil)
	after := newDataContractMockNode("after", nil, nil)
	events := &nodeEvents{}
	result, err := engine.ExecuteFlowDefinition(flow.Flow{
		Nodes: []node.AnyNode{broken, sibling, after},
		Edges: []edge.Edge{{ID: "e", Source: "broken", Target: "after", Type: edge.TypeSuccess}},
	}, nil, &engine.Options{Observer: events})
	require.Error(t, err)
	require.False(t, result.Success)
	require.NoError(t, result.ExecutionResults["sibling"].GetError(), "the other branch still runs")
	reason, _ := skipReasonOf(t, result.ExecutionResults["after"])
	assert.Equal(t, "dependency_failed", reason)
	return result, events
}

// The Cloud worker reports a finished step without a result as completed, so
// a step that fails must always have one.
func TestFailedStepWithoutAResultGetsOne(t *testing.T) {
	tests := []struct {
		name    string
		execute func() (spi.AnyResult, error)
		code    string
		message string
	}{
		{
			name:    "nil result",
			execute: func() (spi.AnyResult, error) { return nil, errors.New("boom") },
			code:    "NODE_FAILED", message: "boom",
		},
		{
			name: "typed nil result",
			execute: func() (spi.AnyResult, error) {
				var result *node.RequestExecutionResult
				return result, errors.New("boom")
			},
			code: "NODE_FAILED", message: "boom",
		},
		{
			name: "user error keeps its code",
			execute: func() (spi.AnyResult, error) {
				return nil, spi.NewUserError("SOME_CODE", "clear message", errors.New("cause"))
			},
			code: "SOME_CODE", message: "clear message",
		},
		{
			name:    "panic",
			execute: func() (spi.AnyResult, error) { panic("token=hunter2") },
			code:    "NODE_FAILED", message: "the runner hit an internal error while it ran this step",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result, events := runBrokenStep(t, test.execute)
			for _, reported := range []spi.AnyResult{result.ExecutionResults["broken"], events.finished["broken"]} {
				require.NotNil(t, reported)
				require.Error(t, reported.GetError())
				base, ok := reported.(*node.RequestExecutionResult)
				require.True(t, ok, "the result has the type of the step's kind")
				require.NotNil(t, base.ErrorCode)
				assert.Equal(t, test.code, *base.ErrorCode)
				assert.Equal(t, test.message, *base.ErrorMsg)
				assert.Nil(t, base.SkipReason)
			}
			assert.NotContains(t, result.Error.Error(), "hunter2")
		})
	}
}

// A panic fails the run it happened in, and the cleanup of that run still runs.
func TestPanicInAStepStillRunsCleanup(t *testing.T) {
	broken := &brokenNode{
		DataContractMockNode: newDataContractMockNode("broken", nil, nil),
		execute:              func() (spi.AnyResult, error) { panic("defect") },
	}
	server, calls := failingPathServer(t)
	cleanup, err := node.UnmarshalNode([]byte(requestNode("rollback", "always", "POST", server.URL+"/rollback")))
	require.NoError(t, err)

	result, err := engine.ExecuteFlowDefinition(flow.Flow{
		Nodes: []node.AnyNode{broken, cleanup},
		Edges: []edge.Edge{{ID: "e", Source: "broken", Target: "rollback", Type: edge.TypeFailure}},
	}, nil, &engine.Options{Ctx: context.Background()})

	require.Error(t, err)
	require.False(t, result.Success)
	assert.Equal(t, []string{"POST /rollback"}, calls.all())
}
