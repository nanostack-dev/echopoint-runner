package runtime

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog/log"
)

const (
	reporterMaxBatchEvents = 16
	reporterMaxBatchBytes  = 32 * 1024
	reporterFlushInterval  = 150 * time.Millisecond
)

type jobEventReporter struct {
	client         *controlplane.Client
	jobID          uuid.UUID
	executionID    uuid.UUID
	runnerID       string
	bootID         uuid.UUID
	requestTimeout time.Duration
	traceContext   spi.TraceContext
	// onRefused is called once, when the control plane first refuses the job's events.
	onRefused func()

	mu           sync.Mutex
	nextSequence int64
	pending      []controlplane.RunnerProgressEvent
	pendingBytes int

	flushMu sync.Mutex
	stopCh  chan struct{}
	doneCh  chan struct{}
}

func newJobEventReporter(
	client *controlplane.Client,
	job *controlplane.ClaimedJob,
	runnerID string,
	bootID uuid.UUID,
	requestTimeout time.Duration,
	onRefused func(),
) *jobEventReporter {
	reporter := &jobEventReporter{
		client:         client,
		jobID:          job.JobID,
		executionID:    job.ExecutionID,
		runnerID:       runnerID,
		bootID:         bootID,
		requestTimeout: requestTimeout,
		traceContext:   job.TraceContext,
		onRefused:      sync.OnceFunc(onRefused),
		stopCh:         make(chan struct{}),
		doneCh:         make(chan struct{}),
	}

	go reporter.run()
	return reporter
}

func (r *jobEventReporter) run() {
	defer close(r.doneCh)

	ticker := time.NewTicker(reporterFlushInterval)
	defer ticker.Stop()

	for {
		select {
		case <-r.stopCh:
			return
		case <-ticker.C:
			ctx, cancel := context.WithTimeout(context.Background(), r.requestTimeout)
			if err := r.Flush(ctx); err != nil {
				log.Warn().Err(err).Str("job_id", r.jobID.String()).Msg("failed to flush runner progress batch")
			}
			cancel()
		}
	}
}

func (r *jobEventReporter) Close() {
	close(r.stopCh)
	<-r.doneCh
}

func (r *jobEventReporter) LastSequencePtr() *int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.nextSequence == 0 {
		return nil
	}

	value := r.nextSequence
	return &value
}

func (r *jobEventReporter) FlowStarted(evt engine.FlowStartedEvent) {
	if err := r.enqueue(string(spi.EventFlowStarted), flowStartedPayload{
		ExecutionID: r.executionID.String(),
		FlowName:    evt.FlowName,
		Timestamp:   evt.StartedAt.Format(time.RFC3339),
	}); err != nil {
		log.Warn().Err(err).Str("job_id", r.jobID.String()).Msg("failed to enqueue flow.started event")
	}
}

func (r *jobEventReporter) NodeStarted(evt engine.NodeStartedEvent) {
	if err := r.enqueue(string(spi.EventNodeStarted), nodeStartedPayload{
		NodeID:      evt.NodeID,
		DisplayName: evt.DisplayName,
		NodeType:    string(evt.NodeType),
		Timestamp:   evt.StartedAt.Format(time.RFC3339),
	}); err != nil {
		log.Warn().
			Err(err).
			Str("job_id", r.jobID.String()).
			Str("node_id", evt.NodeID).
			Msg("failed to enqueue node.started event")
	}
}

func (r *jobEventReporter) NodeFinished(evt engine.NodeFinishedEvent) {
	payload := nodeFinishedPayload{
		NodeID:      evt.NodeID,
		DisplayName: evt.DisplayName,
		Duration:    evt.DurationMs,
		Timestamp:   evt.FinishedAt.Format(time.RFC3339),
	}

	// Always ship the engine's full result (the source of truth) — for failures
	// too, so assertion results and response detail survive.
	payload.Result = r.encodableResult(evt)

	eventType := spi.EventNodeCompleted
	if evt.Result != nil && evt.Result.GetError() == nil {
		succeeded := true
		payload.Success = &succeeded
	} else {
		eventType = spi.EventNodeFailed
		if evt.Result != nil && evt.Result.GetError() != nil {
			payload.Error = evt.Result.GetError().Error()
		} else {
			payload.Error = "node execution failed"
		}
	}

	if err := r.enqueue(string(eventType), payload); err != nil {
		log.Warn().
			Err(err).
			Str("job_id", r.jobID.String()).
			Str("node_id", evt.NodeID).
			Msg("failed to enqueue node terminal event")
	}
}

// encodableResult returns the node's result, or the result without its values
// when JSON cannot encode one of them, such as a NaN. An event that never
// encodes would stay at the head of the queue and block every later one, and
// the control plane refuses to complete a job whose events are missing.
func (r *jobEventReporter) encodableResult(evt engine.NodeFinishedEvent) spi.AnyResult {
	stripper, ok := evt.Result.(interface {
		WithoutValues() *spi.BaseExecutionResult
	})
	if !ok {
		return evt.Result
	}
	_, err := json.Marshal(evt.Result)
	if err == nil {
		return evt.Result
	}
	log.Error().
		Err(err).
		Str("job_id", r.jobID.String()).
		Str("node_id", evt.NodeID).
		Msg("node result cannot be encoded; reporting it without its values")
	return stripper.WithoutValues()
}

func (r *jobEventReporter) FlowFinished(evt engine.FlowFinishedEvent) {
	if evt.Result == nil {
		return
	}
	_ = evt
}

// FlushWithRetry sends every pending event, retrying a transient failure with
// backoff until ctx ends. The deadline of ctx is the whole retry budget.
func (r *jobEventReporter) FlushWithRetry(ctx context.Context) error {
	return controlplane.RetryTransient(ctx, controlplane.Backoff{}, "send_events", r.Flush)
}

// Flush sends every pending event in batches the control plane accepts. A
// failed flush puts its batch back, so the backlog can outgrow one request.
func (r *jobEventReporter) Flush(ctx context.Context) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()

	for {
		sent, err := r.flushBatch(ctx)
		if err != nil || !sent {
			return err
		}
	}
}

func (r *jobEventReporter) flushBatch(ctx context.Context) (bool, error) {
	batch, batchBytes := r.drainPending()
	if len(batch) == 0 {
		return false, nil
	}

	traced := spi.WithTraceContext(ctx, r.traceContext)
	response, err := r.client.SendJobEvents(traced, r.jobID, controlplane.SendJobEventsRequest{
		RunnerID: r.runnerID,
		BootID:   r.bootID,
		Events:   batch,
	})
	if err != nil {
		r.prependPending(batch, batchBytes)
		if r.onRefused != nil && controlplane.AreEventsRefused(err) {
			r.onRefused()
		}
		return false, err
	}

	lastAccepted := response.LastAcceptedSequence
	if lastAccepted >= batch[len(batch)-1].Sequence {
		return true, nil
	}

	remaining := make([]controlplane.RunnerProgressEvent, 0, len(batch))
	remainingBytes := 0
	for _, event := range batch {
		if event.Sequence <= lastAccepted {
			continue
		}
		remaining = append(remaining, event)
		remainingBytes += eventSize(event)
	}
	r.prependPending(remaining, remainingBytes)
	return false, nil
}

func (r *jobEventReporter) enqueue(eventType string, payload any) error {
	r.mu.Lock()
	r.nextSequence++
	event := controlplane.RunnerProgressEvent{
		Sequence: r.nextSequence,
		Type:     spi.EventType(eventType),
		Payload:  payload,
	}
	r.pending = append(r.pending, event)
	r.pendingBytes += eventSize(event)
	shouldFlush := len(r.pending) >= reporterMaxBatchEvents || r.pendingBytes >= reporterMaxBatchBytes
	r.mu.Unlock()

	if !shouldFlush {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), r.requestTimeout)
	defer cancel()
	return r.Flush(ctx)
}

func (r *jobEventReporter) drainPending() ([]controlplane.RunnerProgressEvent, int) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(r.pending) == 0 {
		return nil, 0
	}

	count, bytes := 0, 0
	for count < len(r.pending) && count < reporterMaxBatchEvents {
		size := eventSize(r.pending[count])
		if count > 0 && bytes+size > reporterMaxBatchBytes {
			break
		}
		bytes += size
		count++
	}

	batch := append([]controlplane.RunnerProgressEvent(nil), r.pending[:count]...)
	r.pending = append([]controlplane.RunnerProgressEvent(nil), r.pending[count:]...)
	r.pendingBytes -= bytes
	if len(r.pending) == 0 {
		r.pendingBytes = 0
	}
	return batch, bytes
}

func (r *jobEventReporter) prependPending(events []controlplane.RunnerProgressEvent, bytes int) {
	if len(events) == 0 {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(events, r.pending...)
	r.pendingBytes += bytes
}

func eventSize(event controlplane.RunnerProgressEvent) int {
	encoded, err := json.Marshal(event)
	if err != nil {
		return 0
	}

	return len(encoded)
}
