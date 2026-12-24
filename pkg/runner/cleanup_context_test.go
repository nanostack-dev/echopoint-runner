package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runTime     = 150 * time.Millisecond
	cleanupTime = 5 * time.Second
)

// rollbackTarget counts the rollbacks a flow sent and how many it answered.
type rollbackTarget struct {
	*httptest.Server

	received atomic.Int32
	answered atomic.Int32
}

func newRollbackTarget(t *testing.T, answerAfter time.Duration) *rollbackTarget {
	t.Helper()
	target := &rollbackTarget{}
	target.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		target.received.Add(1)
		select {
		case <-r.Context().Done():
			return
		case <-time.After(answerAfter):
		}
		target.answered.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(target.Close)
	return target
}

// deployThenRollback is a step of the given length and the always step that
// undoes it.
func deployThenRollback(deployMs int, url string) string {
	return fmt.Sprintf(`{"name":"deploy","version":"1.0","nodes":[
		{"id":"deploy","display_name":"Deploy","type":"delay","data":{"duration":%d}},
		{"id":"rollback","display_name":"Roll back","type":"request","run_when":"always",
		 "data":{"method":"POST","url":"%s","timeout":10000}}],
		"edges":[{"id":"e","source":"deploy","target":"rollback","type":"success"}]}`, deployMs, url)
}

func runWithGrace(
	ctx context.Context, t *testing.T, definition string, grace time.Duration,
) (*spi.FlowExecutionResult, error) {
	t.Helper()
	parsed, err := flow.ParseFromJSON([]byte(definition))
	require.NoError(t, err)
	return runner.Run(*parsed, nil, runner.WithContext(ctx), runner.WithTimeLimit(runTime, grace))
}

func TestRollbackIsSentWhenTheRunReachesItsDeadline(t *testing.T) {
	target := newRollbackTarget(t, 0)

	result, err := runWithGrace(t.Context(), t, deployThenRollback(60_000, target.URL), cleanupTime)

	require.Error(t, err, "the run still fails: its deadline cut a step")
	assert.False(t, result.Success)
	require.Error(t, result.ExecutionResults["deploy"].GetError())
	require.NoError(t, result.ExecutionResults["rollback"].GetError())
	assert.EqualValues(t, 1, target.answered.Load())
}

func TestRollbackUnderWayAtTheDeadlineFinishes(t *testing.T) {
	target := newRollbackTarget(t, 2*runTime)

	result, err := runWithGrace(t.Context(), t, deployThenRollback(1, target.URL), cleanupTime)

	require.NoError(t, err)
	assert.True(t, result.Success)
	assert.EqualValues(t, 1, target.answered.Load())
}

func TestCleanupEndsWithItsOwnContext(t *testing.T) {
	target := newRollbackTarget(t, time.Minute)
	started := time.Now()

	result, err := runWithGrace(t.Context(), t, deployThenRollback(60_000, target.URL), runTime)

	require.Error(t, err)
	require.Error(t, result.ExecutionResults["rollback"].GetError())
	assert.EqualValues(t, 1, target.received.Load())
	assert.Less(t, time.Since(started), 5*time.Second)
}

// A run that lost its lease may already run elsewhere, so its steps must not
// act any more, cleanup included.
func TestStoppedRunSendsNoRollback(t *testing.T) {
	target := newRollbackTarget(t, 0)
	lease, lose := context.WithCancel(t.Context())
	lose()

	_, err := runWithGrace(lease, t, deployThenRollback(60_000, target.URL), cleanupTime)

	require.Error(t, err)
	assert.Zero(t, target.received.Load())
}

func TestRollbackStopsWhenTheRunIsStoppedAfterItsDeadline(t *testing.T) {
	target := newRollbackTarget(t, time.Minute)
	lease, lose := context.WithCancel(t.Context())
	defer lose()
	go func() {
		for target.received.Load() == 0 {
			time.Sleep(time.Millisecond)
		}
		lose()
	}()
	started := time.Now()

	result, err := runWithGrace(lease, t, deployThenRollback(60_000, target.URL), time.Minute)

	require.Error(t, err)
	require.Error(t, result.ExecutionResults["rollback"].GetError())
	assert.Less(t, time.Since(started), 5*time.Second)
}

func TestRollbackInsideALoopIsSentWhenTheRunReachesItsDeadline(t *testing.T) {
	target := newRollbackTarget(t, 0)
	definition := `{"name":"loop","version":"1.0","edges":[],"nodes":[
		{"id":"each","display_name":"Each","type":"loop","data":{"items":[1,2,3],"body":` +
		deployThenRollback(60_000, target.URL) + `}}]}`

	_, err := runWithGrace(t.Context(), t, definition, cleanupTime)

	require.Error(t, err)
	assert.EqualValues(t, 1, target.answered.Load(), "only the item under way has something to undo")
}

// A poll's own timeout_ms is not the run's deadline: it still ends the body.
func TestPollTimeoutStillEndsTheBodyCleanup(t *testing.T) {
	target := newRollbackTarget(t, 0)
	definition := `{"name":"poll","version":"1.0","edges":[],"nodes":[
		{"id":"until","display_name":"Until","type":"poll","data":{"interval_ms":10,"timeout_ms":50,"body":` +
		deployThenRollback(60_000, target.URL) + `},
		"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.x"},
			"operator_type":"equals","operator_data":{"value":1}}]}]}`

	_, err := runWithGrace(t.Context(), t, definition, cleanupTime)

	require.Error(t, err)
	assert.Zero(t, target.received.Load())
}

// The first module ends in time but cleans up past the deadline. The second one
// then starts too late to do anything, so its rollback would undo work that
// never ran.
func TestModuleReachedAfterTheDeadlineSendsNoRollback(t *testing.T) {
	first := newRollbackTarget(t, 2*runTime)
	second := newRollbackTarget(t, 0)
	parsed, err := flow.ParseFromJSON([]byte(`{"name":"two","version":"1.0","nodes":[
		{"id":"one","display_name":"One","type":"module","data":{"flow_id":"first"}},
		{"id":"two","display_name":"Two","type":"module","data":{"flow_id":"second"}}],
		"edges":[{"id":"e","source":"one","target":"two","type":"success"}]}`))
	require.NoError(t, err)

	_, err = runner.Run(*parsed, nil,
		runner.WithContext(t.Context()),
		runner.WithTimeLimit(runTime, cleanupTime),
		runner.WithReferencedFlows(flow.ReferencedFlowRegistry{
			"first":  {FlowDefinition: json.RawMessage(deployThenRollback(1, first.URL))},
			"second": {FlowDefinition: json.RawMessage(deployThenRollback(1, second.URL))},
		}),
	)

	require.Error(t, err)
	assert.EqualValues(t, 1, first.answered.Load())
	assert.Zero(t, second.received.Load())
}
