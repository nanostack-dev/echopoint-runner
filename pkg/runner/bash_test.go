//go:build linux || darwin

package runner_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const bashSecret = "bash-secret-token-never-reported"

// nodeFields decodes a reported node result: the redactor reports a masked
// result as a JSON tree, not as its typed struct.
func nodeFields(t *testing.T, result spi.AnyResult) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encoded, &fields))
	return fields
}

func bashFlow(t *testing.T, definition string) flow.Flow {
	t.Helper()
	parsed, err := flow.ParseFromJSON([]byte(definition))
	require.NoError(t, err)
	return *parsed
}

// A secret input passed to a bash command through env is masked in what the
// command printed, in the node's outputs and inputs, in the downstream node that
// reads its stdout, in progress events, the flow result and the error.
func TestRun_BashNodeMasksSecretInputsPassedThroughEnv(t *testing.T) {
	definition := `{
		"name":"bash",
		"initialInputs":{"TOKEN":"set at launch"},
		"nodes":[
			{"id":"sh","type":"bash","data":{
				"command":"echo \"out:$TOKEN\"; echo \"err:$TOKEN\" >&2; exit 4",
				"env":{"TOKEN":"{{TOKEN}}"}}, "assertions":[],"outputs":[]},
			{"id":"after","type":"bash","run_when":"always","data":{
				"command":"case \"$PREV\" in *\"$TOKEN\"*) echo real;; *) echo masked;; esac",
				"env":{"PREV":"{{sh.stdout}}","TOKEN":"{{TOKEN}}"}}, "assertions":[],"outputs":[]}
		],
		"edges":[{"id":"e","source":"sh","target":"after"}]}`
	logs := captureLogs(t)
	observer := &recordingObserver{}
	result, err := runner.Run(bashFlow(t, definition), map[string]any{"TOKEN": bashSecret},
		runner.WithObserver(observer), runner.WithSecretInputKeys([]string{"TOKEN"}), runner.WithBashEnabled(true),
	)
	require.Error(t, err)
	require.NotNil(t, result)
	assert.False(t, result.Success)
	assert.Equal(t, "BASH_EXIT_NONZERO", spi.ErrorCode(err))

	failed := nodeFields(t, result.ExecutionResults["sh"])
	assert.Equal(t, "out:"+redact.Mask+"\n", failed["stdout"])
	assert.Equal(t, "err:"+redact.Mask+"\n", failed["stderr"])
	assert.InDelta(t, 4, failed["exit_code"], 0)
	assert.Equal(t, "BASH_EXIT_NONZERO", failed["error_code"])
	assert.Equal(t, "command exited with status 4", failed["error_message"])
	outputs, ok := failed["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "out:"+redact.Mask+"\n", outputs["stdout"])

	after := nodeFields(t, result.ExecutionResults["after"])
	assert.Equal(t, "real", strings.TrimSpace(after["stdout"].(string)),
		"a downstream node reads the real stdout; only the reports are masked")

	reported := []string{logs.String(), err.Error()}
	for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
		encoded, marshalErr := json.Marshal(value)
		require.NoError(t, marshalErr)
		reported = append(reported, string(encoded))
	}
	for _, part := range reported {
		assert.NotContains(t, part, bashSecret)
	}
}

// A secret that straddles the 64 KiB cut is left out whole: the cut moves back
// to where it starts, so no readable part of it remains.
func TestRun_BashNodeCutsBeforeASecretAtTheTruncationBoundary(t *testing.T) {
	definition := `{
		"name":"bash",
		"initialInputs":{"TOKEN":"set at launch"},
		"nodes":[{"id":"sh","type":"bash","data":{
			"command":"head -c 65530 /dev/zero | tr '\\0' a; printf '%s' \"$TOKEN\"",
			"env":{"TOKEN":"{{TOKEN}}"}}, "assertions":[],"outputs":[]}],
		"edges":[]}`
	result, err := runner.Run(bashFlow(t, definition), map[string]any{"TOKEN": bashSecret},
		runner.WithSecretInputKeys([]string{"TOKEN"}), runner.WithBashEnabled(true),
	)
	require.NoError(t, err)
	sh := nodeFields(t, result.ExecutionResults["sh"])
	assert.Equal(t, strings.Repeat("a", 65530), sh["stdout"])
	assert.Equal(t, true, sh["stdout_truncated"])
}

// The stdout of a bash node is published for {{node_id.stdout}} references, and
// assertions and declared outputs read its result body.
func TestRun_BashNodePublishesItsOutputs(t *testing.T) {
	definition := `{
		"name":"bash",
		"nodes":[
			{"id":"sh","type":"bash","data":{"command":"printf '{\"id\":42}'"},
			 "assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.exit_code"},
			   "operator_type":"equals","operator_data":{"value":0}}],
			 "outputs":[{"name":"out","extractor":{"type":"json_path","path":"$.stdout"}}]},
			{"id":"next","type":"bash","data":{"command":"printf '%s|%s' \"$PREV\" \"$OUT\"",
			 "env":{"PREV":"{{sh.stdout}}","OUT":"{{sh.out}}"}}, "assertions":[],"outputs":[]}
		],
		"edges":[{"id":"e","source":"sh","target":"next"}]}`
	result, err := runner.Run(bashFlow(t, definition), nil, runner.WithBashEnabled(true))
	require.NoError(t, err)
	assert.True(t, result.Success)
	next, ok := result.ExecutionResults["next"].(*node.BashExecutionResult)
	require.True(t, ok)
	assert.Equal(t, `{"id":42}|{"id":42}`, next.Stdout)
	assert.Equal(t, `{"id":42}`, result.FinalOutputs["sh.stdout"])
	assert.Equal(t, 0, result.FinalOutputs["sh.exit_code"])
}

// A short secret output extracted from stdout is withheld by name, and stdout
// and stderr, which carry it, are masked with it.
func TestRun_BashNodeSealsItsStreamsWhenASecretOutputIsWithheld(t *testing.T) {
	definition := `{"name":"bash","nodes":[{"id":"sh","type":"bash","data":{"command":"printf 1234; printf 1234 >&2"},
		"assertions":[],"outputs":[{"name":"pin","secret":true,"extractor":{"type":"json_path","path":"$.stdout"}}]}],
		"edges":[]}`
	observer := &recordingObserver{}
	result, err := runner.Run(bashFlow(t, definition), nil, runner.WithObserver(observer), runner.WithBashEnabled(true))
	require.NoError(t, err)
	sh := nodeFields(t, result.ExecutionResults["sh"])
	outputs, ok := sh["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, redact.Mask, outputs["stdout"])
	assert.Equal(t, redact.Mask, outputs["stderr"])
	assert.Equal(t, redact.Mask, outputs["pin"])
	for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
		encoded, marshalErr := json.Marshal(value)
		require.NoError(t, marshalErr)
		assert.NotContains(t, string(encoded), "1234")
	}
}

// A library consumer that does not opt in runs no bash command.
func TestRun_BashNodeIsOffByDefault(t *testing.T) {
	definition := `{"name":"bash","nodes":[{"id":"sh","type":"bash","data":{"command":"echo hi"},
		"assertions":[],"outputs":[]}],"edges":[]}`
	result, err := runner.Run(bashFlow(t, definition), nil)
	require.Error(t, err)
	assert.Equal(t, node.BashNotEnabledCode, spi.ErrorCode(err))
	assert.False(t, result.Success)
}
