package runtime

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// videoShareOfGrace is the inverse of the share of the shutdown grace period that videos may
// take. The rest is for the end of the run and its report: a run that is not reported within the
// period is lost, and its video with it.
const videoShareOfGrace = 4

// jobVideos sends the videos of one job to the control plane, before the events of their nodes.
type jobVideos struct {
	client   *controlplane.Client
	jobID    uuid.UUID
	runnerID string
	bootID   uuid.UUID
	// open ends when a stopping runner has no more time for videos.
	open context.Context //nolint:containedctx // it is the life of the runner, not of a call
}

func (v jobVideos) SaveBrowserVideo(ctx context.Context, nodeID string, video node.BrowserVideoFile) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(v.open, cancel)()
	return v.client.SaveNodeVideo(ctx, v.jobID, v.runnerID, v.bootID, nodeID, video)
}

// Open implements node.ClosingBrowserVideos: a conversion must not cost a stopping runner the report
// of its run either.
func (v jobVideos) Open() context.Context { return v.open }

// closeVideosAfter ends the conversions and the uploads some time after ctx has ended. A runner that
// waits for its runs without a limit lets them finish.
func (r *Runtime) closeVideosAfter(ctx context.Context) {
	if r.config.ShutdownGracePeriod <= 0 {
		return
	}
	context.AfterFunc(ctx, func() {
		time.AfterFunc(r.config.ShutdownGracePeriod/videoShareOfGrace, r.closeVideos)
	})
}
