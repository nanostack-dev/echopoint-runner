package runner_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

// The operator's own error quotes the value it could not compare. The report
// does not repeat it.
func TestUnevaluatedBranchCaseLeavesOutTheValue(t *testing.T) {
	const secret = "s3cr3t-token-value"
	flowDef := parseFlow(t, `{"version":"1.0","name":"t","initialInputs":{"token":""},
		"edges":[{"id":"e","source":"router","target":"next","type":"success"}],"nodes":[
		{"id":"router","type":"branch","data":{"target":"{{token}}","cases":[
			{"when":{"extractor_type":"body","extractor_data":{},
				"operator_type":"greater_than","operator_data":{"value":3}},"target":"next"}]}},
		{"id":"next","type":"delay","data":{"duration":1}}]}`)

	result, err := runner.Run(flowDef, map[string]any{"token": secret}, runner.WithSecretInputKeys([]string{"token"}))

	require.NoError(t, err)
	encoded, err := json.Marshal(result.ExecutionResults["router"])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"reason":"body greater_than: cannot compare the value it found"`)
	assert.NotContains(t, string(encoded), secret)
}

// A secret output this short is not masked by value, so the reason must not hold
// it at all.
func TestUnevaluatedBranchCaseLeavesOutAShortSecretOutput(t *testing.T) {
	const pin = "zq7x"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"pin":"` + pin + `"}`))
	}))
	t.Cleanup(server.Close)
	flowDef := parseFlow(t, `{"version":"1.0","name":"t","edges":[
		{"id":"a","source":"mint","target":"router","type":"success"},
		{"id":"b","source":"router","target":"next","type":"success"}],"nodes":[
		{"id":"mint","type":"request","data":{"method":"GET","url":"`+server.URL+`"},
		 "outputs":[{"name":"pin","secret":true,"extractor":{"type":"json_path","path":"$.pin"}}]},
		{"id":"router","type":"branch","data":{"target":"{{mint.pin}}","cases":[
			{"when":{"extractor_type":"body","extractor_data":{},
				"operator_type":"greater_than","operator_data":{"value":3}},"target":"next"}]}},
		{"id":"next","type":"delay","data":{"duration":1}}]}`)

	result, err := runner.Run(flowDef, nil)

	require.NoError(t, err)
	encoded, err := json.Marshal(result.ExecutionResults["router"])
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"reason":"body greater_than: cannot compare the value it found"`)
	assert.NotContains(t, string(encoded), pin)
}
