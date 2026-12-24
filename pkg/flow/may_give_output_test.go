package flow_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMayGiveOutput(t *testing.T) {
	parsed, err := flow.ParseFromJSON([]byte(`{"name": "f", "version": "1.0", "edges": [], "nodes": [
		{"id": "vars", "type": "set_variable", "data": {"variables": {"items": []}}},
		{"id": "bound", "type": "module", "data": {"flow_id": "m", "output_bindings": {"id": "create.id"}}},
		{"id": "open", "type": "module", "data": {"flow_id": "m"}}
	]}`))
	require.NoError(t, err)
	vars, bound, open := parsed.Nodes[0], parsed.Nodes[1], parsed.Nodes[2]

	assert.True(t, flow.MayGiveOutput(vars, "items"))
	assert.True(t, flow.MayGiveOutput(vars, "items.0.id"), "a path into a declared output")
	assert.False(t, flow.MayGiveOutput(vars, "itemsTypo"))
	assert.False(t, flow.MayGiveOutput(bound, "resourceId"))
	assert.True(t, flow.MayGiveOutput(open, "resourceId"), "a module without bindings exports what its flow gives")
}
