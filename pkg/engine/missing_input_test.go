package engine_test

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/edge"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const inputValidationFailed = "NODE_INPUT_VALIDATION_FAILED"

// nodeEvents records the node events of a run, as a transport reports them.
type nodeEvents struct {
	engine.NoopObserver

	mu       sync.Mutex
	started  []string
	finished map[string]spi.AnyResult
}

func (o *nodeEvents) NodeStarted(evt engine.NodeStartedEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.started = append(o.started, evt.NodeID)
}

func (o *nodeEvents) NodeFinished(evt engine.NodeFinishedEvent) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.finished == nil {
		o.finished = make(map[string]spi.AnyResult)
	}
	o.finished[evt.NodeID] = evt.Result
}

func runObserved(
	t *testing.T, inputs map[string]any, nodes, edges []string,
) (*spi.FlowExecutionResult, *nodeEvents) {
	t.Helper()
	definition := `{"name": "missing input", "version": "1.0", "nodes": [` + strings.Join(nodes, ",") +
		`], "edges": [` + strings.Join(edges, ",") + `]}`
	allowed := make([]string, 0, len(inputs))
	for key := range inputs {
		allowed = append(allowed, key)
	}
	parsed, err := flow.ParseFromJSONWithOptions([]byte(definition), flow.ParseOptions{
		AllowedInitialInputKeys: allowed,
	})
	require.NoError(t, err)
	events := &nodeEvents{}
	result, _ := engine.ExecuteFlowDefinition(*parsed, inputs, &engine.Options{Observer: events})
	require.NotNil(t, result)
	return result, events
}

// wireResult is the part of a node result the API and the CLI read.
type wireResult struct {
	NodeID       string  `json:"node_id"`
	DisplayName  string  `json:"display_name"`
	NodeType     string  `json:"node_type"`
	ErrorCode    string  `json:"error_code"`
	ErrorMessage string  `json:"error_message"`
	SkipReason   *string `json:"skip_reason"`
}

func requireInputFailure(t *testing.T, result spi.AnyResult, message string) {
	t.Helper()
	require.NotNil(t, result, "a step that fails on a missing input reports a result")
	require.Error(t, result.GetError(), "the result is failed, so a transport reports node.failed")
	assert.Equal(t, message, result.GetError().Error())
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var wire wireResult
	require.NoError(t, json.Unmarshal(encoded, &wire))
	assert.Equal(t, inputValidationFailed, wire.ErrorCode)
	assert.Equal(t, message, wire.ErrorMessage)
	assert.Nil(t, wire.SkipReason, "the step failed; it was not skipped")
	assert.Equal(t, result.GetNodeID(), wire.NodeID)
	assert.NotEmpty(t, wire.DisplayName)
	assert.NotEmpty(t, wire.NodeType)
}

// An automation launched by hand has ghpush = {}: the step reading
// {{ghpush.ref}} fails, and the run says so on that step.
func TestMissingInput_FailsTheStepWithAResult(t *testing.T) {
	server, calls := failingPathServer(t)
	result, events := runObserved(t, map[string]any{"ghpush": map[string]any{}},
		[]string{
			requestNode("health", "", "GET", server.URL+"/health/{{ghpush.ref}}"),
			requestNode("after", "", "GET", server.URL+"/after"),
			requestNode("on-failure", "always", "POST", server.URL+"/on-failure"),
			requestNode("cleanup", "always", "DELETE", server.URL+"/cleanup"),
			requestNode("rollback-after", "always", "POST", server.URL+"/rollback-after"),
		},
		[]string{
			edgeJSON("health", "after", "success"),
			edgeJSON("health", "on-failure", "failure"),
			edgeJSON("after", "cleanup", "success"),
			edgeJSON("after", "rollback-after", "failure"),
		},
	)

	const message = `Step "health" needs {{ghpush.ref}}, but the run input "ghpush" has no "ref"`
	require.False(t, result.Success)
	require.EqualError(t, result.Error, message, "the run repeats the step's message once")
	requireInputFailure(t, result.ExecutionResults["health"], message)

	assert.Contains(t, events.started, "health", "the step is announced like any other failed step")
	requireInputFailure(t, events.finished["health"], message)

	reason, skipMessage := skipReasonOf(t, result.ExecutionResults["after"])
	assert.Equal(t, "dependency_failed", reason)
	assert.Equal(t, `Skipped because step "health" failed`, skipMessage)
	reason, _ = skipReasonOf(t, result.ExecutionResults["rollback-after"])
	assert.Equal(t, "routed_away_by_branch", reason, "after was skipped, not failed")
	assert.ElementsMatch(t, []string{"POST /on-failure", "DELETE /cleanup"}, calls.all())
}

func TestMissingInput_MessageNamesWhereTheValueShouldComeFrom(t *testing.T) {
	tests := []struct {
		name    string
		needs   string
		inputs  map[string]any
		outputs map[string]any
		message string
	}{
		{
			name: "run input absent", needs: "token",
			message: `Step "check" needs {{token}}, but the run has no input "token"`,
		},
		{
			name: "field absent from a run input", needs: "hook.body.ref",
			inputs:  map[string]any{"hook": map[string]any{"body": map[string]any{}}},
			message: `Step "check" needs {{hook.body.ref}}, but the run input "hook" has no "body.ref"`,
		},
		{
			name: "dotted run input", needs: "webhook.url.path",
			inputs:  map[string]any{"webhook.url": "https://example.test"},
			message: `Step "check" needs {{webhook.url.path}}, but the run input "webhook.url" has no "path"`,
		},
		{
			name: "output absent from an earlier step", needs: "create.id",
			outputs: map[string]any{"other": 1},
			message: `Step "check" needs {{create.id}}, but step "create" gave no output "id"`,
		},
		{
			name: "field absent from an output", needs: "create.user.id",
			outputs: map[string]any{"user": map[string]any{}},
			message: `Step "check" needs {{create.user.id}}, but step "create" gave no output "user.id"`,
		},
		{
			name: "unknown step or input", needs: "ghost.id",
			message: `Step "check" needs {{ghost.id}}, but the run has no step or input "ghost"`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			create := newDataContractMockNode("create", nil, nil)
			create.outputs = test.outputs
			check := newDataContractMockNode("check", []string{test.needs}, nil)

			result, err := engine.ExecuteFlowDefinition(flow.Flow{
				Nodes: []node.AnyNode{create, check},
				Edges: []edge.Edge{{ID: "e", Source: "create", Target: "check", Type: "success"}},
			}, test.inputs, nil)

			require.EqualError(t, err, test.message)
			requireInputFailure(t, result.ExecutionResults["check"], test.message)
		})
	}
}

// Several values missing at once: the message names the same one on every run.
func TestMissingInput_NamesTheFirstMissingValueInOrder(t *testing.T) {
	check := newDataContractMockNode("check", []string{"zone", "account"}, nil)
	_, err := engine.ExecuteFlowDefinition(flow.Flow{Nodes: []node.AnyNode{check}}, nil, nil)
	require.EqualError(t, err, `Step "check" needs {{account}}, but the run has no input "account"`)
}
