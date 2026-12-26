package engine_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loopNodeJSON(id, items, body string) string {
	return `{"id": "` + id + `", "display_name": "` + id + `", "type": "loop", "data": {
		"items": ` + items + `, "body": {"name": "body", "version": "1.0", "nodes": [` + body + `], "edges": []}}}`
}

func setVariableJSON(id, name, value string) string {
	return `{"id": "` + id + `", "display_name": "` + id + `", "type": "set_variable",
		"data": {"variables": {"` + name + `": ` + value + `}}}`
}

// A loop's results output is an array like any other: a second loop visits
// each element. Taken as one item, the second loop passed after one iteration.
func TestLoop_IteratesTheResultsOfAnotherLoop(t *testing.T) {
	result := runFailureEdgeFlow(t,
		[]string{
			loopNodeJSON("create", `["a", "b", "c"]`, setVariableJSON("made", "id", `"{{item}}"`)),
			loopNodeJSON("remove", `"{{create.results}}"`, setVariableJSON("gone", "element", `"{{{item}}}"`)),
		},
		[]string{edgeJSON("create", "remove", "success")},
	)

	require.True(t, result.Success, "%v", result.Error)
	assert.Equal(t, 3, result.FinalOutputs["remove.count"])
	assert.Equal(t, []map[string]any{
		{"gone.element": map[string]any{"made.id": "a"}},
		{"gone.element": map[string]any{"made.id": "b"}},
		{"gone.element": map[string]any{"made.id": "c"}},
	}, result.FinalOutputs["remove.results"])
}

// A body is its own scope, so its nodes may reuse an ID of the outer flow.
func TestLoop_BodyMayHoldALoopOrPollOfTheSameID(t *testing.T) {
	inner := loopNodeJSON("each", `[1, 2]`, setVariableJSON("seen", "index", `"{{{index}}}"`))
	result := runFailureEdgeFlow(t, []string{loopNodeJSON("each", `["a", "b"]`, inner)}, nil)

	require.True(t, result.Success, "%v", result.Error)
	assert.Equal(t, 2, result.FinalOutputs["each.count"])

	poll := func(body string) string {
		return `{"id": "wait", "display_name": "wait", "type": "poll",
			"data": {"interval_ms": 1, "max_attempts": 1,
				"body": {"name": "body", "version": "1.0", "nodes": [` + body + `], "edges": []}},
			"assertions": [{"extractor_type": "json_path", "extractor_data": {"path": "$"},
				"operator_type": "not_empty", "operator_data": {}}]}`
	}
	result = runFailureEdgeFlow(t, []string{poll(poll(setVariableJSON("seen", "x", `"1"`)))}, nil)
	require.True(t, result.Success, "%v", result.Error)
}
