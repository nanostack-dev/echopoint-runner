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

// jobFiles sends the videos and the downloads of one job to the control plane, before the events of their nodes.
type jobFiles struct {
	client   *controlplane.Client
	jobID    uuid.UUID
	runnerID string
	bootID   uuid.UUID
	// open ends when a stopping runner has no more time for videos.
	open context.Context //nolint:containedctx // it is the life of the runner, not of a call
}

func (f jobFiles) SaveBrowserVideo(ctx context.Context, nodeID string, video node.BrowserVideoFile) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(f.open, cancel)()
	return f.client.SaveNodeVideo(ctx, f.jobID, f.runnerID, f.bootID, nodeID, video)
}

// StoreBrowserDownload implements node.BrowserDownloadStore. The node ends ctx with Open.
func (f jobFiles) StoreBrowserDownload(
	ctx context.Context, nodeID string, step int, download node.BrowserDownloadFile,
) error {
	return f.client.SaveNodeDownload(ctx, f.jobID, f.runnerID, f.bootID, nodeID, step, download)
}

// Open implements node.ClosingBrowserVideos and node.BrowserDownloadStore: a conversion must not cost a stopping runner the report
// of its run either.
func (f jobFiles) Open() context.Context { return f.open }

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
