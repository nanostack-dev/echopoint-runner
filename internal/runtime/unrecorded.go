package runtime

import (
	"context"

	"github.com/google/uuid"

	configpkg "github.com/nanostack-dev/echopoint-runner/internal/config"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// RunUnrecorded is RunOne for the Job of an unrecorded run. The control plane
// gets heartbeats while the flow runs and one discard at the end, however the run
// ended. The result goes to the caller only, and the videos to videos.
func RunUnrecorded(
	ctx context.Context,
	config configpkg.Config,
	jobToken string,
	bootID uuid.UUID,
	job *controlplane.ClaimedJob,
	browsers *node.BrowserHost,
	videos node.BrowserVideos,
) (Outcome, error) {
	r, active := newOneShot(config, jobToken, bootID, job, browsers)
	r.unrecorded = true
	outcome, err := r.executeUnrecorded(ctx, active, videos)
	outcome.DiscardError = r.client.Discard(spi.WithTraceContext(ctx, job.TraceContext), job.JobID)
	return outcome, err
}

func (r *Runtime) executeUnrecorded(
	ctx context.Context, active *activeJob, videos node.BrowserVideos,
) (Outcome, error) {
	// The lease lasts until the flow has stopped, also after a cancel.
	stopHeartbeats := r.startHeartbeats(context.WithoutCancel(ctx))
	defer stopHeartbeats()
	runCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.cancelOnRejection(active, cancel)

	result, err := r.runFlow(runCtx, active.job, engine.NoopObserver{}, videos)
	if err == nil {
		return Outcome{Status: jobStatusCompleted, Result: result}, nil
	}
	message, _ := failureOf(result, err)
	outcome := Outcome{Status: jobStatusFailed, Result: result, ErrorMessage: &message}
	if r.isRejected(active.job.JobID) {
		return outcome, errLeaseRejected
	}
	return outcome, nil
}
