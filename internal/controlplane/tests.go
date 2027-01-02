package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	// maxTestsAnswerBytes holds the largest batch with room to spare: 20 KiB for
	// each of 200 tests.
	maxTestsAnswerBytes = 4 << 20
	// maxRefusalBytes cuts the text of an error answer, which the node reports.
	maxRefusalBytes = 1 << 10
)

var (
	errTestsAnswerTooLarge = fmt.Errorf("the answer is larger than %d bytes", maxTestsAnswerBytes)
	// errNoAnswer marks a call whose connection failed before the last byte of the
	// answer. Over HTTP/2 the cause can be a stream error, which is no net.Error.
	errNoAnswer = errors.New("no complete answer")
)

var _ node.TestBatches = (*Client)(nil)

// StartTests implements node.TestBatches. Echopoint keys the tests on the run and
// the node, so a repeat after a lost answer starts no test twice.
func (c *Client) StartTests(ctx context.Context, address string) (node.TestBatch, error) {
	return c.callTests(ctx, "start_tests", http.MethodPut, address)
}

// ReadTests implements node.TestBatches.
func (c *Client) ReadTests(ctx context.Context, address string) (node.TestBatch, error) {
	return c.callTests(ctx, "read_tests", http.MethodGet, address)
}

// StopTests implements node.TestBatches.
func (c *Client) StopTests(ctx context.Context, address string) (node.TestBatch, error) {
	return c.callTests(ctx, "stop_tests", http.MethodDelete, address)
}

func (c *Client) callTests(ctx context.Context, operation, method, address string) (node.TestBatch, error) {
	var batch node.TestBatch
	err := RetryTransient(ctx, c.backoff, operation, func(ctx context.Context) error {
		var err error
		batch, err = c.tryTests(ctx, method, address)
		return err
	})
	return batch, refusalOf(err)
}

// tryTests calls address, which Echopoint gave the run, with the job token alone:
// the headers of a self-hosted client hold its API key.
func (c *Client) tryTests(ctx context.Context, method, address string) (node.TestBatch, error) {
	req, err := http.NewRequestWithContext(ctx, method, address, nil)
	if err != nil {
		return node.TestBatch{}, fmt.Errorf("build request: %w", withoutAddress(err))
	}
	token, _ := spi.JobTokenFromContext(ctx)
	req.Header.Set("X-Job-Token", token)
	req.Header.Set("Accept", "application/json")
	spi.TraceContextFromContext(ctx).SetHeaders(req.Header)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return node.TestBatch{}, fmt.Errorf("%w: %w", errNoAnswer, withoutAddress(err))
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxTestsAnswerBytes+1))
	switch {
	case err != nil:
		return node.TestBatch{}, fmt.Errorf("%w: %w", errNoAnswer, err)
	case resp.StatusCode != http.StatusOK:
		return node.TestBatch{}, testsStatusError(resp, answer)
	case len(answer) > maxTestsAnswerBytes:
		return node.TestBatch{}, errTestsAnswerTooLarge
	}
	var batch node.TestBatch
	if err = json.Unmarshal(answer, &batch); err != nil {
		return node.TestBatch{}, fmt.Errorf("decode the tests: %w", err)
	}
	return batch, nil
}

// testsStatusError is readAPIError with the wait that the answer asks for, and
// without the body of an answer that is not the API's, such as a proxy's page.
func testsStatusError(resp *http.Response, answer []byte) error {
	err := readAPIError(resp.StatusCode, answer)
	if statusErr, ok := errors.AsType[*StatusError](err); ok {
		statusErr.RetryAfter = retryAfter(resp.Header, time.Now())
		if statusErr.Code == "" {
			statusErr.Detail = http.StatusText(resp.StatusCode)
		}
		statusErr.Message, statusErr.Detail = cutRefusal(statusErr.Message), cutRefusal(statusErr.Detail)
	}
	return err
}

func cutRefusal(text string) string {
	if len(text) <= maxRefusalBytes {
		return text
	}
	return strings.ToValidUTF8(text[:maxRefusalBytes], "") + "…"
}

// refusalOf turns a refusal of the tests (409) into a spi.UserError with Echopoint's
// code: the author of the flow can act on it. Any other error stays as it is, a
// fault of the two programs.
func refusalOf(err error) error {
	statusErr, ok := errors.AsType[*StatusError](err)
	if !ok || statusErr.Code == "" || statusErr.StatusCode != http.StatusConflict {
		return err
	}
	message := statusErr.Message
	if message == "" {
		message = "Echopoint refused to run the tests"
	}
	return spi.NewUserError(statusErr.Code, message, nil)
}

// withoutAddress takes the address of the call out of a transport error.
func withoutAddress(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok {
		return urlErr.Err
	}
	return err
}

// retryAfter reads a Retry-After header: seconds or a date. It is 0 without one.
func retryAfter(header http.Header, now time.Time) time.Duration {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.ParseUint(value, 10, 31); err == nil {
		return time.Duration(seconds) * time.Second
	}
	if date, err := http.ParseTime(value); err == nil {
		return max(date.Sub(now), 0)
	}
	return 0
}
