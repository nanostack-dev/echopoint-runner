package runtime

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// jobTests calls the control plane for the run_tests nodes of one Job. They read
// more often than the heartbeat, so they usually learn first that the run is over:
// the Job is then rejected, as by a heartbeat, and none of its steps starts anymore.
type jobTests struct {
	tests  node.TestBatches
	jobID  uuid.UUID
	reject func(jobID uuid.UUID)
}

func (r *Runtime) testsOf(job *controlplane.ClaimedJob) node.TestBatches {
	return jobTests{tests: r.client, jobID: job.JobID, reject: r.markJobRejected}
}

// StartTests implements node.TestBatches.
func (t jobTests) StartTests(ctx context.Context, address string) (node.TestBatch, error) {
	batch, err := t.tests.StartTests(ctx, address)
	return batch, t.runOver(err)
}

// ReadTests implements node.TestBatches.
func (t jobTests) ReadTests(ctx context.Context, address string) (node.TestBatch, error) {
	batch, err := t.tests.ReadTests(ctx, address)
	return batch, t.runOver(err)
}

// StopTests implements node.TestBatches.
func (t jobTests) StopTests(ctx context.Context, address string) (node.TestBatch, error) {
	batch, err := t.tests.StopTests(ctx, address)
	return batch, t.runOver(err)
}

func (t jobTests) runOver(err error) error {
	if !controlplane.IsJobTokenRefused(err) && !controlplane.IsJobGone(err) {
		return err
	}
	log.Warn().Err(err).Str("job_id", t.jobID.String()).
		Msg("the control plane ended the run while it waited for tests")
	t.reject(t.jobID)
	return fmt.Errorf("%w: %w", node.ErrRunOver, err)
}
