package runner_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

// The error of a condition can quote the value it read, so a secret one is
// masked there as everywhere else in the result.
func TestUnevaluatedBranchCaseMasksASecretValue(t *testing.T) {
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
	assert.Contains(t, string(encoded), `"unevaluated_cases":[{`)
	assert.NotContains(t, string(encoded), secret)
}
