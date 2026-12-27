package node_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/dynamicvars"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The control plane refuses a launch whose module flow does not exist, so a
// snapshot missing one is its fault and stays a runner-level error.
func TestModuleNode_MissingReferencedFlowIsNotUserError(t *testing.T) {
	n := &node.ModuleNode{
		ID: "module-1", NodeType: spi.KindModule,
		Data: node.ModuleData{FlowID: "missing-flow"},
	}

	_, err := n.Execute(spi.ExecutionContext{ModuleExecutor: &fakePollExecutor{}})

	if err == nil {
		t.Fatal("expected a missing referenced flow to fail")
	}
	if _, ok := spi.AsUserError(err); ok {
		t.Fatalf("expected a runner fault, got UserError %v", err)
	}
}

func TestModuleNode_ResolvesDynamicVariablesInInputBindings(t *testing.T) {
	dynamics := dynamicvars.New("exec-module")
	runID, err := dynamics.Resolve("runId", nil)
	require.NoError(t, err)
	exec := &fakeModuleExecutor{result: cannedResult(nil)}
	n := &node.ModuleNode{
		ID: "module-1", NodeType: spi.KindModule,
		Data: node.ModuleData{FlowID: "child", InputBindings: map[string]any{"name": "org-{{$runId}}"}},
	}

	_, err = n.Execute(spi.ExecutionContext{
		ModuleExecutor: exec,
		ModuleResolver: staticResolver{"child": {FlowDefinition: []byte(`{}`)}},
		DynamicVars:    dynamics,
	})

	require.NoError(t, err)
	require.Len(t, exec.calls, 1)
	assert.Equal(t, "org-"+runID, exec.calls[0].inputs["name"])
}
