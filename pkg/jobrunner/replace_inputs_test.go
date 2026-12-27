package jobrunner_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/stretchr/testify/assert"
)

func TestReplaceInputsReachesEveryFlowThatHasTheName(t *testing.T) {
	inputs := map[string]any{"appUrl": "https://dev", "user": "ann", "key": "dev-key"}
	overrides := map[string]any{"appUrl": "https://dev", "password": "dev-password"}
	referenced := flow.ReferencedFlowRegistry{
		"own":   {InputOverrides: overrides, SecretInputKeys: []string{"password"}},
		"plain": {InputOverrides: map[string]any{"other": "x"}},
	}
	job := jobrunner.Job{Inputs: inputs, SecretInputKeys: []string{"key"}, ReferencedFlows: referenced}

	job.ReplaceInputs(map[string]any{
		"appUrl": "http://localhost:3000", "key": "my-key", "password": "my-password", "token": "my-token",
	}, []string{"token"})

	assert.Equal(t, map[string]any{
		"appUrl": "http://localhost:3000", "user": "ann",
		"key": "my-key", "password": "my-password", "token": "my-token",
	}, job.Inputs)
	// password is plain here and secret in a function: secret wins, everywhere.
	assert.Equal(t, []string{"key", "password", "token"}, job.SecretInputKeys)
	assert.Equal(t, map[string]any{"appUrl": "http://localhost:3000", "password": "my-password"},
		job.ReferencedFlows["own"].InputOverrides)
	assert.Contains(t, job.ReferencedFlows["own"].SecretInputKeys, "password")
	assert.Equal(t, map[string]any{"other": "x"}, job.ReferencedFlows["plain"].InputOverrides)

	assert.Equal(t, "https://dev", inputs["appUrl"], "the map of the caller stays")
	assert.Equal(t, "https://dev", overrides["appUrl"], "the map of the function stays")
	assert.Equal(t, []string{"password"}, referenced["own"].SecretInputKeys)
}

func TestReplaceInputsGivesASecretAsText(t *testing.T) {
	referenced := flow.ReferencedFlowRegistry{"own": {
		InputOverrides: map[string]any{"pin": "1"}, SecretInputKeys: []string{"pin"},
	}}
	job := jobrunner.Job{ReferencedFlows: referenced}
	values := map[string]any{"pin": int64(48291734), "big": 1234567890123456.0, "on": true, "plain": int64(3)}
	job.ReplaceInputs(values, []string{"big", "on"})

	assert.Equal(t, map[string]any{
		"pin": "48291734", "big": "1234567890123456", "on": "true", "plain": int64(3),
	}, job.Inputs)
	assert.Equal(t, "48291734", job.ReferencedFlows["own"].InputOverrides["pin"])
	assert.Equal(t, int64(48291734), values["pin"], "the map of the caller stays")
}

func TestReplaceInputsWithoutAValueChangesNothing(t *testing.T) {
	job := jobrunner.Job{Inputs: map[string]any{"appUrl": "https://dev"}}
	job.ReplaceInputs(nil, nil)
	assert.Equal(t, jobrunner.Job{Inputs: map[string]any{"appUrl": "https://dev"}}, job)
}
