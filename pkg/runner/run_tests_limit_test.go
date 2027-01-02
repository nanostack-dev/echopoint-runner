package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// endlessTests is an Echopoint whose tests run until they are stopped.
type endlessTests struct{ stoppedAt time.Time }

func (*endlessTests) StartTests(context.Context, string) (node.TestBatch, error) {
	return node.TestBatch{Status: "running", Total: 1, Tests: []node.TestRun{{Status: "running"}}}, nil
}

func (e *endlessTests) ReadTests(ctx context.Context, address string) (node.TestBatch, error) {
	return e.StartTests(ctx, address)
}

func (e *endlessTests) StopTests(context.Context, string) (node.TestBatch, error) {
	e.stoppedAt = time.Now()
	return node.TestBatch{Status: "cancelled", Total: 1}, nil
}

// A Cloud run lasts as long as the default timeout of the step, which starts later.
func TestTestsTimeOutBeforeTheRunReachesItsLimit(t *testing.T) {
	const limit = time.Second
	target := newRollbackTarget(t, 0)
	parsed, err := flow.ParseFromJSONWithOptions(fmt.Appendf(nil, `{"name":"deploy","version":"1.0","nodes":[
		{"id":"tests","display_name":"Tests","type":"run_tests","data":{}},
		{"id":"rollback","display_name":"Roll back","type":"request","run_when":"always",
		 "data":{"method":"POST","url":"%s"}}],
		"edges":[{"id":"e","source":"tests","target":"rollback","type":"failure"}]}`, target.URL),
		flow.ParseOptions{AllowedInitialInputKeys: []string{"run_tests.url"}})
	require.NoError(t, err)
	tests := &endlessTests{}
	started := time.Now()

	result, err := runner.Run(*parsed, map[string]any{"run_tests.url": "https://echopoint.test/tests"},
		runner.WithContext(spi.WithJobToken(node.WithTestBatches(t.Context(), tests), "job-token")),
		runner.WithTimeLimit(limit, cleanupTime))

	require.Error(t, err)
	assert.EqualValues(t, 1, target.answered.Load(), "the step behind the failure edge runs")
	assert.Less(t, tests.stoppedAt.Sub(started), limit)
	raw, err := json.Marshal(result.ExecutionResults["tests"])
	require.NoError(t, err)
	assert.Contains(t, string(raw), `"error_code":"TESTS_TIMEOUT"`)
}
