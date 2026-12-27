package engine_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A loop's assertions read the {results, count} of all its iterations.
func TestLoopAssertionsReadTheCountOfAllIterations(t *testing.T) {
	run := func(count string) (*node.LoopExecutionResult, error) {
		parsed, err := flow.ParseFromJSON([]byte(`{
			"name": "f", "version": "1.0", "edges": [],
			"nodes": [{"id": "each", "type": "loop",
				"data": {"items": ["a", "b", "c"], "body": {"name": "body", "version": "1.0", "edges": [],
					"nodes": [{"id": "keep", "type": "set_variable", "data": {"variables": {"seen": "{{item}}"}}}]}},
				"assertions": [{"extractor_type": "json_path", "extractor_data": {"path": "$.count"},
					"operator_type": "equals", "operator_data": {"value": "` + count + `"}}]}]
		}`))
		require.NoError(t, err)
		result, err := engine.ExecuteFlowDefinition(*parsed, map[string]any{}, nil)
		return spi.MustAs[*node.LoopExecutionResult](result.ExecutionResults["each"]), err
	}

	loop, err := run("3")
	require.NoError(t, err)
	require.Len(t, loop.AssertionResults, 1)
	assert.True(t, loop.AssertionResults[0].Passed)
	assert.Equal(t, 3, loop.Outputs["count"])

	loop, err = run("99")
	require.Error(t, err)
	require.NotNil(t, loop.ErrorCode)
	assert.Equal(t, "ASSERTION_FAILED", *loop.ErrorCode)
}
