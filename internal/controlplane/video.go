package controlplane

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/internal/redirect"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// videoLimits bound the upload of one video or download. The run waits for it, and it is worth less than
// the end of the run.
type videoLimits struct {
	// budget is for all attempts together. 10 MiB take 84 s at 1 Mbit/s.
	budget time.Duration
	// answer is how long the server may be silent once it has the whole file.
	answer time.Duration
	// attempts are few: an Echopoint without this path answers 404 as an edge proxy does while it
	// reroutes.
	attempts int
	backoff  Backoff
}

const (
	defaultVideoBudget   = 2 * time.Minute
	defaultVideoAnswer   = 30 * time.Second
	defaultVideoAttempts = 4
)

func defaultVideoLimits() videoLimits {
	return videoLimits{
		budget: defaultVideoBudget, answer: defaultVideoAnswer, attempts: defaultVideoAttempts,
		backoff: Backoff{Initial: time.Second},
	}
}

// newVideoClient has connections of its own. On the one that all other calls share, a file of
// 50 MiB on a slow line would hold up the heartbeats that keep the lease of the job.
func newVideoClient(limits videoLimits) *http.Client {
	transport := newTransport(defaultLiveness())
	transport.ResponseHeaderTimeout = limits.answer
	return &http.Client{Transport: transport, CheckRedirect: redirect.WithinOrigin}
}

// SaveNodeVideo uploads the video of a node, in place of an earlier one of that node. It tries
// again while the control plane redeploys. An answer of 413 matches node.ErrBrowserVideoOverLimit.
func (c *Client) SaveNodeVideo(
	ctx context.Context, jobID uuid.UUID, runnerID string, bootID uuid.UUID, nodeID string, video node.BrowserVideoFile,
) error {
	return c.putNodeFile(ctx, "save_video", nodePath(jobID, nodeID)+"/video", runnerID, bootID, nodeFile{
		contentType: video.ContentType, size: video.Size, content: video.Content,
		overLimit: node.ErrBrowserVideoOverLimit,
	})
}

// SaveNodeDownload uploads the file that a step of a node downloaded, as SaveNodeVideo does. An
// answer of 413 matches node.ErrBrowserDownloadOverLimit.
func (c *Client) SaveNodeDownload(
	ctx context.Context, jobID uuid.UUID, runnerID string, bootID uuid.UUID, nodeID string, step int,
	file node.BrowserDownloadFile,
) error {
	path := fmt.Sprintf("%s/downloads/%d", nodePath(jobID, nodeID), step)
	return c.putNodeFile(ctx, "save_download", path, runnerID, bootID, nodeFile{
		contentType: "application/octet-stream", size: file.Size, content: file.Content,
		overLimit: node.ErrBrowserDownloadOverLimit,
	})
}

func nodePath(jobID uuid.UUID, nodeID string) string {
	return fmt.Sprintf("/runner/jobs/%s/nodes/%s", jobID, url.PathEscape(nodeID))
}

type nodeFile struct {
	contentType string
	size        int64
	content     io.ReaderAt
	overLimit   error // for an answer of 413
}

func (c *Client) putNodeFile(
	ctx context.Context, operation, path, runnerID string, bootID uuid.UUID, file nodeFile,
) error {
	ctx, cancel := context.WithTimeout(ctx, c.videoLimits.budget)
	defer cancel()
	// The other calls name the runner in their JSON.
	target := c.baseURL + path + "?" + url.Values{"runner_id": {runnerID}, "boot_id": {bootID.String()}}.Encode()
	for attempt := 1; ; attempt++ {
		err := c.tryNodeFile(ctx, target, file)
		if err == nil || attempt == c.videoLimits.attempts || !isWorthAnotherUpload(err) {
			return err
		}
		wait := c.videoLimits.backoff.delay(attempt)
		log.Warn().Err(err).Str("operation", operation).Int("attempt", attempt).Dur("retry_in", wait).
			Msg("runner control-plane request failed, retrying")
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return err
		case <-timer.C:
		}
	}
}

func (c *Client) tryNodeFile(ctx context.Context, target string, file nodeFile) error {
	// The transport can still read the body of an attempt that is over, so each one has its own.
	body := func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(file.content, 0, file.size)), nil
	}
	content, _ := body()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, content)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header = c.headers.Clone()
	req.Header.Set("Content-Type", file.contentType)
	spi.TraceContextFromContext(ctx).SetHeaders(req.Header)
	req.ContentLength, req.GetBody = file.size, body
	if file.size == 0 { // With a body, 0 would mean a size that is not known.
		req.Body, req.GetBody = http.NoBody, nil
	}

	resp, err := c.videoClient.Do(req)
	if err != nil {
		return fmt.Errorf("perform request: %w", err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxVideoAnswerBytes))
	switch {
	case resp.StatusCode == http.StatusNoContent:
		return nil
	case err != nil:
		return fmt.Errorf("read response body: %w", err)
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %w", file.overLimit, readAPIError(resp.StatusCode, answer))
	}
	return readAPIError(resp.StatusCode, answer)
}

const maxVideoAnswerBytes = 64 << 10

// isWorthAnotherUpload is IsTransient without a server that was silent for too long, and without
// one that says itself that it has no store.
func isWorthAnotherUpload(err error) bool {
	if failed, ok := errors.AsType[net.Error](err); ok && failed.Timeout() {
		return false
	}
	if answer, ok := errors.AsType[*StatusError](err); ok &&
		answer.StatusCode == http.StatusServiceUnavailable && answer.Code != "" {
		return false
	}
	return IsTransient(err)
}
