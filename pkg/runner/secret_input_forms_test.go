package runner_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A template writes a number and an object as JSON does. fmt writes them as
// 1.2345678e+07 and map[key:value], so a mask built from fmt never matched
// what a command, a query or a body really carried.
func TestSecretInputOfAnyTypeIsMaskedInText(t *testing.T) {
	tests := []struct {
		name   string
		value  any
		leaked []string
	}{
		{"text", "s3cret-text", []string{"s3cret-text"}},
		{"short number", float64(123456), []string{"v=123456"}},
		{"number of seven digits or more", float64(12345678), []string{"v=12345678"}},
		{"number JSON writes with an exponent", 0.000000123456, []string{"0.000000123456"}},
		{"decimal", 1234.5678, []string{"1234.5678"}},
		{
			"object", map[string]any{"token": "supersecret", "pin": float64(87654321)},
			[]string{"supersecret", "87654321"},
		},
		{
			"object of short parts with characters JSON can escape",
			map[string]any{"p": "a&b", "q": "x<y"},
			[]string{"a&b", "x<y"},
		},
		{"array", []any{"supersecret", []any{"nested-secret"}}, []string{"supersecret", "nested-secret"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name":"secret","version":"1.0","edges":[],"nodes":[{
				"id":"print","display_name":"Print","type":"bash",
				"data":{"command":"echo \"v=$SECRET\"; echo \"e=$SECRET\" >&2; exit 3","env":{"SECRET":"{{secret}}"}}}]}`),
				flow.ParseOptions{AllowedInitialInputKeys: []string{"secret"}})
			require.NoError(t, err)

			result, err := runner.Run(*parsed, map[string]any{"secret": test.value},
				runner.WithSecretInputKeys([]string{"secret"}), runner.WithBashEnabled(true))
			require.Error(t, err)

			encoded, marshalErr := json.Marshal(result.ExecutionResults["print"])
			require.NoError(t, marshalErr)
			var wire struct {
				Stdout string `json:"stdout"`
				Stderr string `json:"stderr"`
			}
			require.NoError(t, json.Unmarshal(encoded, &wire))
			assert.Contains(t, wire.Stdout, "***")
			for _, secret := range test.leaked {
				assert.NotContains(t, wire.Stdout, secret)
				assert.NotContains(t, wire.Stderr, secret)
				assert.NotContains(t, err.Error(), strings.TrimPrefix(secret, "v="))
				assert.NotContains(t, fmt.Sprint(result.FinalOutputs), secret)
			}
		})
	}
}

// An empty secret must not turn every {} or [] of the run into a mask.
func TestEmptySecretInputMasksNothingElse(t *testing.T) {
	for _, empty := range []any{nil, "", map[string]any{}, []any{}} {
		parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name":"empty","version":"1.0","edges":[],"nodes":[{
			"id":"print","display_name":"Print","type":"bash","data":{"command":"echo '{} [] null'"}}]}`),
			flow.ParseOptions{AllowedInitialInputKeys: []string{"secret"}})
		require.NoError(t, err)

		result, err := runner.Run(*parsed, map[string]any{"secret": empty},
			runner.WithSecretInputKeys([]string{"secret"}), runner.WithBashEnabled(true))

		require.NoError(t, err)
		assert.Equal(t, "{} [] null\n", result.FinalOutputs["print.stdout"], "%#v", empty)
	}
}

// A URL Go cannot parse is repeated whole in its error, query string included.
func TestSSEErrorForAnInvalidURLLeavesOutItsQuery(t *testing.T) {
	parsed, err := flow.ParseFromJSON([]byte(`{"name":"sse","version":"1.0","edges":[],"nodes":[{
		"id":"stream","display_name":"Stream","type":"sse",
		"data":{"method":"GET","url":"http://host:bad/events?token=LITERAL","timeout_ms":500}}]}`))
	require.NoError(t, err)

	_, err = runner.Run(*parsed, nil)

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "LITERAL")
	assert.Contains(t, err.Error(), "invalid port", "the message still says what is wrong")
}

// A step can read one object inside a secret one, whose parts are too short to
// mask each on its own.
func TestObjectInsideASecretInputIsMasked(t *testing.T) {
	parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name":"secret","version":"1.0","edges":[],"nodes":[{
		"id":"print","display_name":"Print","type":"bash",
		"data":{"command":"echo \"v=$SECRET\"","env":{"SECRET":"{{secret.db}}"}}}]}`),
		flow.ParseOptions{AllowedInitialInputKeys: []string{"secret"}})
	require.NoError(t, err)

	result, err := runner.Run(*parsed,
		map[string]any{"secret": map[string]any{"db": map[string]any{"u": "admin", "p": "pw&1"}}},
		runner.WithSecretInputKeys([]string{"secret"}), runner.WithBashEnabled(true))

	require.NoError(t, err)
	assert.Equal(t, "v=***\n", result.FinalOutputs["print.stdout"])
}
