// PROTOTYPE (branch prototype/run-tests-step). Not for main.

package runtime

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/rs/zerolog/log"
)

// slotLender lets a run that waits for its tests lend them its slot, and only
// them. Freeing the slot for any run would also end the deadlock, but an
// operator who sets one slot relies on it to keep two deploys apart.
//
// The runtime of a one-shot Job (the CLI) holds no runner API key and claims
// nothing, so it lends nothing: its tests run elsewhere.
func (r *Runtime) slotLender(parent *controlplane.ClaimedJob) func(context.Context) func() {
	return func(ctx context.Context) func() {
		// PROTOTYPE_NO_LEND shows the deadlock that lending avoids.
		if r.config.RunnerAPIKey == "" || os.Getenv("PROTOTYPE_NO_LEND") != "" {
			return func() {}
		}
		claimCtx, stop := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for claimCtx.Err() == nil {
				r.runLentJob(claimCtx, parent)
			}
		}()
		return func() {
			stop()
			<-done
		}
	}
}

func (r *Runtime) runLentJob(ctx context.Context, parent *controlplane.ClaimedJob) {
	job, err := r.client.ClaimNext(ctx, controlplane.ClaimNextRequest{
		RunnerID: r.config.RunnerID, BootID: r.bootID,
		MaxParallelFlows: r.config.MaxParallelFlows, Labels: r.config.Labels,
		TestsOf: &parent.ExecutionID,
	})
	if err != nil {
		if !errors.Is(err, controlplane.ErrNoJobAvailable) && ctx.Err() == nil {
			_ = sleepContext(ctx, r.config.ErrorBackoff)
		}
		return
	}
	log.Info().Str("execution_id", job.ExecutionID.String()).
		Str("parent_execution_id", parent.ExecutionID.String()).
		Msg("running a test in the slot its parent run lends")
	active := &activeJob{job: job, startedAt: time.Now().UTC()}
	r.storeActiveJob(active)
	_, _ = r.executeInSlot(context.Background(), active)
}
