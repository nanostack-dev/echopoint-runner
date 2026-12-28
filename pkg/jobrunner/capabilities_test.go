package jobrunner_test

import (
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/stretchr/testify/assert"
)

// A caller that claims jobs itself, such as the CLI's ephemeral run, declares
// what the runner it embeds supports.
func TestCapabilitiesDeclareThisBuildsFeatures(t *testing.T) {
	assert.Contains(t, jobrunner.Capabilities(), "secret_outputs")
	assert.Contains(t, jobrunner.Capabilities(), "form_body")
	assert.Contains(t, jobrunner.Capabilities(), "email_wait")
	assert.Contains(t, jobrunner.Capabilities(), "contract_nodes")
	assert.Contains(t, jobrunner.Capabilities(), "follow_redirects")
}
