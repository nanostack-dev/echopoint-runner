//nolint:testpackage // white-box: drives the unexported progress reporter
package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const controlPlaneMaxEventsPerRequest = 100

type sentEvent struct {
	Sequence int64          `json:"sequence"`
	Type     string         `json:"type"`
	Payload  map[string]any `json:"payload"`
}

func TestJobEventReporter_ABacklogAfterAFailedFlushIsSentInAcceptedBatchSizes(t *testing.T) {
	var (
		mu         sync.Mutex
		failNext   = true
		batchSizes []int
		accepted   int64
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body controlplane.SendJobEventsRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		batchSizes = append(batchSizes, len(body.Events))
		if failNext {
			failNext = false
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if len(body.Events) > controlPlaneMaxEventsPerRequest {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		accepted = body.Events[len(body.Events)-1].Sequence
		_ = json.NewEncoder(w).Encode(controlplane.SendJobEventsResponse{LastAcceptedSequence: accepted})
	}))
	defer server.Close()

	reporter := &jobEventReporter{
		client:         controlplane.NewRunnerClient(controlplane.Config{BaseURL: server.URL}),
		jobID:          uuid.New(),
		requestTimeout: 5 * time.Second,
	}
	ctx := context.Background()
	require.NoError(t, reporter.enqueue("node.started", map[string]string{"n": "0"}))
	require.Error(t, reporter.Flush(ctx))
	for i := range 150 {
		reporter.mu.Lock()
		reporter.nextSequence++
		reporter.pending = append(reporter.pending, controlplane.RunnerProgressEvent{
			Sequence: reporter.nextSequence, Type: "node.started", Payload: map[string]int{"n": i},
		})
		reporter.mu.Unlock()
	}

	require.NoError(t, reporter.FlushWithRetry(ctx))

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, int64(151), accepted, "every event reaches the control plane")
	for _, size := range batchSizes {
		assert.LessOrEqual(t, size, reporterMaxBatchEvents)
	}
}

func reporterAgainst(t *testing.T, statusOf func(sinceFirst time.Duration) int) (*jobEventReporter, *atomic.Int32) {
	t.Helper()
	var (
		mu    sync.Mutex
		first time.Time
		calls atomic.Int32
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body controlplane.SendJobEventsRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		calls.Add(1)
		mu.Lock()
		if first.IsZero() {
			first = time.Now()
		}
		status := statusOf(time.Since(first))
		mu.Unlock()
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		_ = json.NewEncoder(w).Encode(controlplane.SendJobEventsResponse{
			LastAcceptedSequence: body.Events[len(body.Events)-1].Sequence,
		})
	}))
	t.Cleanup(server.Close)

	return reporterWithOnePendingEvent(server.URL), &calls
}

func reporterWithOnePendingEvent(baseURL string) *jobEventReporter {
	reporter := &jobEventReporter{
		client: controlplane.NewRunnerClient(
			controlplane.Config{BaseURL: baseURL, RequestTimeout: time.Second},
		),
		jobID:          uuid.New(),
		requestTimeout: time.Second,
	}
	reporter.mu.Lock()
	reporter.nextSequence = 1
	reporter.pending = []controlplane.RunnerProgressEvent{
		{Sequence: 1, Type: "node.started", Payload: map[string]int{}},
	}
	reporter.mu.Unlock()
	return reporter
}

// The final flush precedes completion, which the control plane refuses while
// events are missing, so it must outlast a short control-plane outage too.
func TestFlushWithRetrySurvivesATwoSecondRunOf503s(t *testing.T) {
	reporter, _ := reporterAgainst(t, func(sinceFirst time.Duration) int {
		if sinceFirst < 2*time.Second {
			return http.StatusServiceUnavailable
		}
		return http.StatusOK
	})
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	require.NoError(t, reporter.FlushWithRetry(ctx))
	assert.Equal(t, int64(1), *reporter.LastSequencePtr())
	reporter.mu.Lock()
	defer reporter.mu.Unlock()
	assert.Empty(t, reporter.pending)
}

// A sequence conflict will not clear on retry; it must not spend the budget.
func TestFlushWithRetryStopsAtOnceOnAConflict(t *testing.T) {
	reporter, calls := reporterAgainst(t, func(time.Duration) int { return http.StatusConflict })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	require.Error(t, reporter.FlushWithRetry(ctx))
	assert.Equal(t, int32(1), calls.Load())
}

// The control plane answers 404 RUNNER_JOB_NOT_FOUND once the job row is gone,
// for example after a workspace delete during the run. That will not clear on
// retry, so the final flush must not hold the runner slot for its whole budget.
func TestFlushWithRetryStopsAtOnceWhenTheAPISaysTheJobIsGone(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"errors":[{"code":"RUNNER_JOB_NOT_FOUND","message":"runner job does not exist"}]}`))
	}))
	t.Cleanup(server.Close)
	reporter := reporterWithOnePendingEvent(server.URL)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	err := reporter.FlushWithRetry(ctx)
	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load())
	// A job the control plane deleted is logged at warn, not error (postmortem
	// echopoint 2026-12-12-runner-events-500-on-deleted-execution).
	assert.Equal(t, zerolog.WarnLevel, reportLevel(err))
}

// A result JSON cannot encode, such as a NaN, must not stay at the head of the
// queue: every later flush would fail on it, and the control plane refuses the
// completion of a job whose events are missing.
func TestAResultJSONCannotEncodeDoesNotBlockTheOtherEvents(t *testing.T) {
	var (
		mu     sync.Mutex
		events []sentEvent
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Events []sentEvent `json:"events"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		events = append(events, body.Events...)
		_ = json.NewEncoder(w).Encode(controlplane.SendJobEventsResponse{
			LastAcceptedSequence: body.Events[len(body.Events)-1].Sequence,
		})
	}))
	t.Cleanup(server.Close)
	reporter := &jobEventReporter{
		client:         controlplane.NewRunnerClient(controlplane.Config{BaseURL: server.URL}),
		jobID:          uuid.New(),
		requestTimeout: time.Second,
	}
	finish := func(id string, value any, err error) {
		result := &node.RequestExecutionResult{
			NodeID: id, DisplayName: id, NodeType: spi.KindRequest,
			Outputs: map[string]any{"value": value}, ExecutedAt: time.Now(),
		}
		result.Fail(err, "ASSERTION_FAILED")
		reporter.NodeFinished(engine.NodeFinishedEvent{
			NodeID: id, DisplayName: id, NodeType: spi.KindRequest, FinishedAt: time.Now(), Result: result,
		})
	}
	finish("passed", math.NaN(), nil)
	finish("failed", math.Inf(1), errors.New("assertion 1 failed"))
	finish("after", 1.5, nil)

	require.NoError(t, reporter.Flush(context.Background()))

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, events, 3)
	assert.Equal(t, []string{"node.completed", "node.failed", "node.completed"},
		[]string{events[0].Type, events[1].Type, events[2].Type})
	for _, event := range events {
		result, ok := event.Payload["result"].(map[string]any)
		require.True(t, ok, "the control plane refuses a completed step without a result")
		assert.Equal(t, "request", result["node_type"])
		assert.Equal(t, event.Payload["nodeId"], result["node_id"])
	}
	failed, _ := events[1].Payload["result"].(map[string]any)
	assert.Equal(t, "ASSERTION_FAILED", failed["error_code"])
	assert.Equal(t, "assertion 1 failed", failed["error_message"])
	after, _ := events[2].Payload["result"].(map[string]any)
	assert.Equal(t, map[string]any{"value": 1.5}, after["outputs"], "an encodable result is sent whole")
}
