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

// videoLimits bound the upload of one video. The run waits for it, and a video is worth less than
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
	ctx, cancel := context.WithTimeout(ctx, c.videoLimits.budget)
	defer cancel()
	// The other calls name the runner in their JSON.
	target := fmt.Sprintf("%s/runner/jobs/%s/nodes/%s/video?%s", c.baseURL, jobID, url.PathEscape(nodeID),
		url.Values{"runner_id": {runnerID}, "boot_id": {bootID.String()}}.Encode())
	for attempt := 1; ; attempt++ {
		err := c.putVideo(ctx, target, video)
		if err == nil || attempt == c.videoLimits.attempts || !isWorthAnotherVideo(err) {
			return err
		}
		wait := c.videoLimits.backoff.delay(attempt)
		log.Warn().Err(err).Str("operation", "save_video").Int("attempt", attempt).Dur("retry_in", wait).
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

func (c *Client) putVideo(ctx context.Context, target string, video node.BrowserVideoFile) error {
	// The transport can still read the body of an attempt that is over, so each one has its own.
	body := func() (io.ReadCloser, error) {
		return io.NopCloser(io.NewSectionReader(video.Content, 0, video.Size)), nil
	}
	content, _ := body()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, content)
	if err != nil {
		return fmt.Errorf("build request: %w", err)
	}
	req.Header = c.headers.Clone()
	req.Header.Set("Content-Type", video.ContentType)
	spi.TraceContextFromContext(ctx).SetHeaders(req.Header)
	req.ContentLength, req.GetBody = video.Size, body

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
		return fmt.Errorf("%w: %w", node.ErrBrowserVideoOverLimit, readAPIError(resp.StatusCode, answer))
	}
	return readAPIError(resp.StatusCode, answer)
}

const maxVideoAnswerBytes = 64 << 10

// isWorthAnotherVideo is IsTransient without a server that was silent for too long, and without
// one that says itself that it has no store.
func isWorthAnotherVideo(err error) bool {
	if failed, ok := errors.AsType[net.Error](err); ok && failed.Timeout() {
		return false
	}
	if answer, ok := errors.AsType[*StatusError](err); ok &&
		answer.StatusCode == http.StatusServiceUnavailable && answer.Code != "" {
		return false
	}
	return IsTransient(err)
}
