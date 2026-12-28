package node

import (
	"context"
	"io"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// BrowserDownloads is the place where the files that the pages of one run download go.
type BrowserDownloads interface {
	// SaveBrowserDownload keeps the file of a step, which counts from 0, in place of an earlier
	// one of that step. Its error does not fail the step, which waits for it. A content that
	// ends with an error is not the whole file.
	//
	// The page chose the name of the file, and it can hold a secret that the run learns later.
	// So it is only in the result of the run, where it is masked: the entry of `downloads` with
	// this step.
	SaveBrowserDownload(ctx context.Context, nodeID string, step int, content io.Reader) error
}

type browserDownloadsKey struct{}

// WithBrowserDownloads returns ctx giving the browser nodes run on it a place for the files
// that they download. Without one, or with nil, only their name, address and size are kept.
func WithBrowserDownloads(ctx context.Context, place BrowserDownloads) context.Context {
	return context.WithValue(ctx, browserDownloadsKey{}, place)
}

// downloadSaver is nil without a place. The steps read and count the rest of the content
// themselves, so a place that fails changes nothing of what they do or report.
func (n *BrowserNode) downloadSaver(ctx context.Context) func(steps.Download, io.Reader) error {
	place, _ := ctx.Value(browserDownloadsKey{}).(BrowserDownloads)
	if place == nil {
		return nil
	}
	return func(download steps.Download, content io.Reader) error {
		if err := place.SaveBrowserDownload(ctx, n.GetID(), download.Step, content); err != nil {
			log.Warn().Str("nodeID", n.GetID()).Int("step", download.Step).
				Str("error", redact.ErrorMessage(ctx, err)).Msg("a download was not saved")
		}
		return nil
	}
}
