package node_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// Echopoint refuses a contract field that its pinned runner drops, so the node
// keeps allow_no_events when it is read and written.
func TestSseNodeKeepsAllowNoEvents(t *testing.T) {
	decoded, err := node.UnmarshalNode([]byte(
		`{"id":"s","type":"sse","data":{"url":"https://api.example/events","allow_no_events":true}}`))
	require.NoError(t, err)

	encoded, err := json.Marshal(decoded)
	require.NoError(t, err)

	var got struct {
		Data map[string]any `json:"data"`
	}
	require.NoError(t, json.Unmarshal(encoded, &got))
	assert.Equal(t, true, got.Data["allow_no_events"])
}
