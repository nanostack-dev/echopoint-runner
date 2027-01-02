package controlplane

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/redirect"
	flowpkg "github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog/log"
)

const (
	nextJobPath   = "/runner/jobs/next"
	eventsPathFmt = "/runner/jobs/%s/events"
	heartbeatPath = "/runner/jobs/heartbeat"
)

var ErrNoJobAvailable = errors.New("no runner job available")

type Client struct {
	baseURL    string
	headers    http.Header
	httpClient *http.Client
	backoff    Backoff
	// videoClient sends the videos of browser nodes, within videoLimits.
	videoClient *http.Client
	videoLimits videoLimits
	// bashEnabled adds CapabilityBashNode to every claim.
	bashEnabled bool
	// browserEnabled adds CapabilityBrowserNode, CapabilityBrowserPageSettings and
	// CapabilityBrowserVideo to every claim.
	browserEnabled bool
}

type Config struct {
	BaseURL        string
	OrganizationID string
	RunnerAPIKey   string
	RequestTimeout time.Duration
	// BashEnabled declares CapabilityBashNode on every claim: the runner's
	// operator enabled the bash node (ECHOPOINT_BASH_ENABLED).
	BashEnabled bool
	// BrowserEnabled declares CapabilityBrowserNode on every claim: the runner's
	// operator enabled the browser node (ECHOPOINT_BROWSER_ENABLED).
	BrowserEnabled bool
}

type ClaimNextRequest struct {
	RunnerID         string    `json:"runner_id"`
	BootID           uuid.UUID `json:"boot_id"`
	MaxParallelFlows int       `json:"max_parallel_flows"`
	// Labels are omitted when empty, so a runner without labels sends the
	// same claim as before labels existed.
	Labels []string `json:"labels,omitempty"`
}

// CapabilitySecretOutputs declares that this runner masks secret node outputs.
// The control plane refuses a job whose flow declares one to a claim without it.
const CapabilitySecretOutputs = "secret_outputs"

// CapabilityFormBody declares that request nodes send `body_encoding: form`
// bodies form-encoded. An older runner would send them as JSON.
const CapabilityFormBody = "form_body"

// CapabilityEmailWait declares that this runner runs `email_wait` nodes: it
// reads the run inbox and derives the text, links and code of a message.
const CapabilityEmailWait = "email_wait"

// CapabilityContractNodes declares that this runner parses and executes
// `input` and `output` contract nodes (ADR-0037).
const CapabilityContractNodes = "contract_nodes"

// CapabilityPostgresNode declares that this runner runs `postgres` nodes: one
// statement on a customer's private PostgreSQL, from a self-hosted runner.
const CapabilityPostgresNode = "postgres_node"

// CapabilityRedisNode declares that this runner runs `redis` nodes: one command
// on a customer's private Redis or Valkey, from a self-hosted runner.
const CapabilityRedisNode = "redis_node"

// CapabilityPostgresRollback declares that this runner runs a `postgres` node
// whose transaction is rollback inside a transaction it always rolls back. An
// older runner would run the statement and keep its writes.
const CapabilityPostgresRollback = "postgres_rollback"

// CapabilityBashNode declares that this runner's operator enabled the `bash`
// node, which runs a shell command on the runner's host. Unlike the others, it
// is not a property of the build: a claim declares it only when the runner
// was started with ECHOPOINT_BASH_ENABLED, and Capabilities never lists it.
const CapabilityBashNode = "bash_node"

// CapabilityBrowserNode declares that this runner's operator enabled the
// `browser` node, which drives Chromium on the runner's host. Like
// CapabilityBashNode it is an opt-in (ECHOPOINT_BROWSER_ENABLED), and
// Capabilities never lists it.
const CapabilityBrowserNode = "browser_node"

// CapabilityBrowserPageSettings declares that this build applies the page
// settings of a `browser` node, such as `device` and `mocks`. An older build
// ignores them, so a request that a mock answers would reach the real server.
// It goes with CapabilityBrowserNode, and Capabilities never lists it.
const CapabilityBrowserPageSettings = "browser_page_settings"

// CapabilityBrowserVideo declares that this build records the `video` of a
// `browser` node and uploads it. An older build ignores the setting without a
// word. It goes with CapabilityBrowserNode, and Capabilities never lists it.
const CapabilityBrowserVideo = "browser_video"

// CapabilityBrowserPageErrors declares that this build fails a `browser` node on
// an error of the page when `fail_on_page_errors` asks for it. An older build
// ignores the setting, so a test would pass that has to fail. It goes with
// CapabilityBrowserNode, and Capabilities never lists it.
const CapabilityBrowserPageErrors = "browser_page_errors"

// CapabilityBrowserSession declares that this build applies `keep_session` and
// `session` of a `browser` node. An older build ignores them, so the pages would open
// signed out. It goes with CapabilityBrowserNode, and Capabilities never lists it.
const CapabilityBrowserSession = "browser_session"

// CapabilityFollowRedirects declares that request and sse nodes apply
// `follow_redirects`. An older runner ignores the setting: it follows no redirect
// in a Cloud job and every redirect elsewhere.
const CapabilityFollowRedirects = "follow_redirects"

// CapabilityRunTestsNode declares that this runner runs `run_tests` nodes: it asks
// Echopoint to run test flows and waits for their verdict.
const CapabilityRunTestsNode = "run_tests_node"

// Capabilities lists what this runner build supports, declared on every claim.
func Capabilities() []string {
	return []string{
		CapabilitySecretOutputs,
		CapabilityFormBody,
		CapabilityEmailWait,
		CapabilityContractNodes,
		CapabilityPostgresNode,
		CapabilityRedisNode,
		CapabilityPostgresRollback,
		CapabilityFollowRedirects,
		CapabilityRunTestsNode,
	}
}

// claimNextBody is the wire form of a claim: the request plus the capabilities
// of this build, which a caller cannot misstate.
type claimNextBody struct {
	ClaimNextRequest

	Capabilities []string `json:"capabilities"`
}

type ClaimedJob struct {
	JobID           uuid.UUID                      `json:"job_id"`
	ExecutionID     uuid.UUID                      `json:"execution_id"`
	FlowID          uuid.UUID                      `json:"flow_id"`
	LeaseExpiresAt  time.Time                      `json:"lease_expires_at"`
	FlowDefinition  json.RawMessage                `json:"flow_definition"`
	Inputs          map[string]any                 `json:"inputs"`
	SecretInputKeys []string                       `json:"secret_input_keys,omitempty"`
	ReferencedFlows flowpkg.ReferencedFlowRegistry `json:"referenced_flows,omitempty"`
	// JobToken is set by a self-hosted claim. A one-shot Job gets it from its own claim.
	JobToken string `json:"job_token,omitempty"`
	// MaxHTTPCallsPerExecution is the organization's HTTP call limit. Zero, from a
	// control plane that does not send it, records calls without a limit.
	MaxHTTPCallsPerExecution int `json:"max_http_calls_per_execution,omitempty"`
	// TraceContext is the claim's W3C trace context; old control planes omit it.
	// The runner sends it on events, complete and webhook-requests calls for this job.
	TraceContext spi.TraceContext `json:"trace_context"`
	// ReplacedSecrets are secrets of the claim that the caller gave other values for.
	// They are masked like the others.
	ReplacedSecrets []string `json:"-"`
}

func (j *ClaimedJob) UnmarshalJSON(data []byte) error {
	type fields ClaimedJob
	var raw fields
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("decode claimed job: %w", err)
	}
	raw.TraceContext = raw.TraceContext.Sanitized()
	*j = ClaimedJob(raw)
	return nil
}

type CompleteJobRequest struct {
	RunnerID          string          `json:"runner_id"`
	BootID            uuid.UUID       `json:"boot_id"`
	Status            string          `json:"status"`
	StartedAt         time.Time       `json:"started_at"`
	CompletedAt       time.Time       `json:"completed_at"`
	DurationMs        int64           `json:"duration_ms"`
	Result            *map[string]any `json:"result,omitempty"`
	ErrorMessage      *string         `json:"error_message,omitempty"`
	ErrorCode         *string         `json:"error_code,omitempty"`
	LastEventSequence *int64          `json:"last_event_sequence,omitempty"`
}

type RunnerProgressEvent struct {
	Sequence int64         `json:"sequence"`
	Type     spi.EventType `json:"type"`
	// Payload is the event-type-specific body, marshalled as a JSON object.
	// It is a typed struct at the call site (see internal/runtime payloads).
	Payload any `json:"payload"`
}

type SendJobEventsRequest struct {
	RunnerID string                `json:"runner_id"`
	BootID   uuid.UUID             `json:"boot_id"`
	Events   []RunnerProgressEvent `json:"events"`
}

type SendJobEventsResponse struct {
	LastAcceptedSequence int64 `json:"last_accepted_sequence"`
}

type HeartbeatRequest struct {
	RunnerID         string      `json:"runner_id"`
	BootID           uuid.UUID   `json:"boot_id"`
	MaxParallelFlows int         `json:"max_parallel_flows"`
	JobIDs           []uuid.UUID `json:"job_ids"`
}

type HeartbeatResult struct {
	JobID          uuid.UUID  `json:"job_id"`
	Status         string     `json:"status"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at"`
}

type APIErrorResponse struct {
	Errors []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

func NewRunnerClient(config Config) *Client {
	headers := http.Header{}
	headers.Set("X-Api-Key", config.RunnerAPIKey)
	headers.Set("X-Organization-Id", config.OrganizationID)
	client := newClient(config.BaseURL, config.RequestTimeout, headers)
	client.bashEnabled = config.BashEnabled
	client.browserEnabled = config.BrowserEnabled
	return client
}

func NewJobClient(baseURL, jobToken string, timeout time.Duration) *Client {
	headers := http.Header{}
	headers.Set("X-Job-Token", jobToken)
	return newClient(baseURL, timeout, headers)
}

func newClient(baseURL string, timeout time.Duration, headers http.Header) *Client {
	return &Client{
		baseURL:     strings.TrimRight(baseURL, "/"),
		headers:     headers,
		videoClient: newVideoClient(defaultVideoLimits()),
		videoLimits: defaultVideoLimits(),
		httpClient: &http.Client{
			Timeout:       timeout,
			Transport:     newTransport(defaultLiveness()),
			CheckRedirect: redirect.WithinOrigin,
		},
	}
}

// Liveness bounds how long a control-plane connection may go silent before the
// client gives up on it. Every request to the control plane shares one HTTP/2
// connection, so a connection that stops carrying packets (a stalled path to
// the edge) would otherwise hold every in-flight claim, heartbeat and event
// until the request timeout.
type Liveness struct {
	// DialTimeout bounds a new TCP connection.
	DialTimeout time.Duration
	// TLSHandshakeTimeout bounds the TLS handshake of a new connection.
	TLSHandshakeTimeout time.Duration
	// SendPingTimeout is how long an HTTP/2 connection may receive no frame
	// before the client sends a PING to check it.
	SendPingTimeout time.Duration
	// PingTimeout is how long the client waits for the PING answer before it
	// closes the connection and fails the requests on it.
	PingTimeout time.Duration
}

const (
	defaultDialTimeout     = 10 * time.Second
	defaultTLSTimeout      = 10 * time.Second
	defaultSendPingTimeout = 10 * time.Second
	defaultPingTimeout     = 5 * time.Second
	tcpKeepAlive           = 15 * time.Second
)

func defaultLiveness() Liveness {
	return Liveness{
		DialTimeout:         defaultDialTimeout,
		TLSHandshakeTimeout: defaultTLSTimeout,
		SendPingTimeout:     defaultSendPingTimeout,
		PingTimeout:         defaultPingTimeout,
	}
}

func newTransport(liveness Liveness) *http.Transport {
	transport := &http.Transport{}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	dialer := &net.Dialer{Timeout: liveness.DialTimeout, KeepAlive: tcpKeepAlive}
	transport.DialContext = dialer.DialContext
	transport.TLSHandshakeTimeout = liveness.TLSHandshakeTimeout
	transport.ForceAttemptHTTP2 = true
	transport.HTTP2 = &http.HTTP2Config{
		SendPingTimeout: liveness.SendPingTimeout,
		PingTimeout:     liveness.PingTimeout,
	}
	return transport
}

// claimCapabilities is Capabilities plus the nodes that the operator enabled.
func (c *Client) claimCapabilities() []string {
	capabilities := Capabilities()
	if c.bashEnabled {
		capabilities = append(capabilities, CapabilityBashNode)
	}
	if c.browserEnabled {
		capabilities = append(
			capabilities,
			CapabilityBrowserNode,
			CapabilityBrowserPageSettings,
			CapabilityBrowserVideo,
			CapabilityBrowserPageErrors,
			CapabilityBrowserSession,
		)
	}
	return capabilities
}

func (c *Client) ClaimNext(ctx context.Context, request ClaimNextRequest) (*ClaimedJob, error) {
	startedAt := time.Now()
	statusCode, responseBody, requestErr := c.postJSON(
		ctx, nextJobPath, claimNextBody{ClaimNextRequest: request, Capabilities: c.claimCapabilities()},
	)
	if requestErr != nil {
		log.Warn().
			Err(requestErr).
			Str("operation", "claim_next").
			Dur("duration", time.Since(startedAt)).
			Msg("runner control-plane request failed")
		return nil, requestErr
	}
	log.Info().
		Str("operation", "claim_next").
		Int("status_code", statusCode).
		Dur("duration", time.Since(startedAt)).
		Msg("runner control-plane request completed")

	if statusCode == http.StatusNoContent {
		return nil, ErrNoJobAvailable
	}
	if statusCode != http.StatusOK {
		return nil, readAPIError(statusCode, responseBody)
	}

	var claimed ClaimedJob
	if decodeErr := json.Unmarshal(responseBody, &claimed); decodeErr != nil {
		return nil, fmt.Errorf("decode claimed runner job: %w", decodeErr)
	}

	return &claimed, nil
}

// Complete reports the job's final status. It retries a transient failure (a
// 5xx, 429, edge 404, network error or attempt timeout) until ctx ends, so the
// deadline of ctx is the completion budget, and stops at once on any other
// answer. Every attempt sends the same body. Only the control plane's job-token
// path (Cloud and ephemeral jobs) recognises it as a repeat of a completion that
// already landed. The runner-API-key path that a self-hosted daemon uses does
// not yet: a retry after a lost or timed-out response gets 409
// RUNNER_JOB_COMPLETION_REJECTED for a job that is already complete, until
// echopoint gives runnerJobService.Complete the same digest replay.
func (c *Client) Complete(ctx context.Context, jobID uuid.UUID, request CompleteJobRequest) error {
	path := fmt.Sprintf("/runner/jobs/%s/complete", jobID.String())
	return RetryTransient(ctx, c.backoff, "complete", func(ctx context.Context) error {
		statusCode, responseBody, requestErr := c.postJSON(ctx, path, request)
		if requestErr != nil {
			return requestErr
		}
		if statusCode == http.StatusNoContent {
			return nil
		}
		return readAPIError(statusCode, responseBody)
	})
}

// discardBudget bounds a discard with its retries. Somebody waits for the end of
// the run, and the control plane deletes a run whose lease is over anyway.
const discardBudget = 15 * time.Second

// Discard ends the job of an unrecorded run: the control plane deletes the run
// and everything that belongs to it. It retries a transient failure within
// discardBudget, also when ctx has ended: that is how a cancelled run leaves
// nothing. An API that no longer knows the job has deleted it already, which is
// what the caller wants.
func (c *Client) Discard(ctx context.Context, jobID uuid.UUID) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), discardBudget)
	defer cancel()
	path := fmt.Sprintf("/runner/jobs/%s/discard", jobID.String())
	return RetryTransient(ctx, c.backoff, "discard", func(ctx context.Context) error {
		statusCode, responseBody, requestErr := c.post(ctx, path, nil)
		if requestErr != nil {
			return requestErr
		}
		if statusCode == http.StatusNoContent {
			return nil
		}
		err := readAPIError(statusCode, responseBody)
		// A 404 without an API code is from the edge proxy, see IsTransient.
		if statusCode == http.StatusNotFound && !IsTransient(err) {
			return nil
		}
		return err
	})
}

func (c *Client) SendJobEvents(
	ctx context.Context,
	jobID uuid.UUID,
	request SendJobEventsRequest,
) (*SendJobEventsResponse, error) {
	path := fmt.Sprintf(eventsPathFmt, jobID.String())
	statusCode, responseBody, requestErr := c.postJSON(ctx, path, request)
	if requestErr != nil {
		return nil, requestErr
	}
	if statusCode != http.StatusOK {
		return nil, readAPIError(statusCode, responseBody)
	}

	var response SendJobEventsResponse
	if decodeErr := json.Unmarshal(responseBody, &response); decodeErr != nil {
		return nil, fmt.Errorf("decode runner events response: %w", decodeErr)
	}

	return &response, nil
}

func (c *Client) Heartbeat(ctx context.Context, request HeartbeatRequest) ([]HeartbeatResult, error) {
	statusCode, responseBody, requestErr := c.postJSON(ctx, heartbeatPath, request)
	if requestErr != nil {
		return nil, requestErr
	}

	if statusCode != http.StatusOK {
		return nil, readAPIError(statusCode, responseBody)
	}

	var results []HeartbeatResult
	if decodeErr := json.Unmarshal(responseBody, &results); decodeErr != nil {
		return nil, fmt.Errorf("decode heartbeat response: %w", decodeErr)
	}

	return results, nil
}

func FlowExecutionResultToPayload(result *spi.FlowExecutionResult) (map[string]any, error) {
	if result == nil {
		return map[string]any{}, nil
	}

	encoded, err := json.Marshal(result)
	if err != nil {
		return nil, fmt.Errorf("encode flow execution result: %w", err)
	}

	var payload map[string]any
	if decodeErr := json.Unmarshal(encoded, &payload); decodeErr != nil {
		return nil, fmt.Errorf("decode flow execution result payload: %w", decodeErr)
	}
	if payload["execution_results"] == nil {
		payload["execution_results"] = map[string]any{}
	}
	if payload["final_outputs"] == nil {
		payload["final_outputs"] = map[string]any{}
	}

	return payload, nil
}

func (c *Client) postJSON(ctx context.Context, path string, payload any) (int, []byte, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("marshal request body: %w", err)
	}
	return c.post(ctx, path, bodyBytes)
}

// post sends a JSON body, or none when body is nil.
func (c *Client) post(ctx context.Context, path string, body []byte) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return 0, nil, fmt.Errorf("build request: %w", err)
	}

	req.Header = c.headers.Clone()
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	spi.TraceContextFromContext(ctx).SetHeaders(req.Header)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("perform request: %w", err)
	}
	defer resp.Body.Close()

	responseBody, readErr := io.ReadAll(resp.Body)
	if readErr != nil {
		return 0, nil, fmt.Errorf("read response body: %w", readErr)
	}

	return resp.StatusCode, responseBody, nil
}

// StatusError is a non-success HTTP status returned by the control plane.
type StatusError struct {
	StatusCode int
	// Code is the control plane's API error code. It is empty when the body
	// carries none, as in an answer from the edge proxy instead of the API.
	Code   string
	Detail string
	// Message is the API's own text, without the code that Detail starts with.
	Message string
	// RetryAfter is how long the answer asks to wait, 0 when it does not say or
	// the caller does not read it.
	RetryAfter time.Duration
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("control plane error (%d): %s", e.StatusCode, e.Detail)
}

func readAPIError(statusCode int, body []byte) error {
	var apiErr APIErrorResponse
	if unmarshalErr := json.Unmarshal(body, &apiErr); unmarshalErr == nil && len(apiErr.Errors) > 0 {
		first := apiErr.Errors[0]
		return &StatusError{
			StatusCode: statusCode, Code: first.Code, Message: first.Message,
			Detail: first.Code + ": " + first.Message,
		}
	}

	return &StatusError{StatusCode: statusCode, Detail: strings.TrimSpace(string(body))}
}

// IsJobGone reports whether the control plane answered that the job no longer
// exists (404 RUNNER_JOB_NOT_FOUND). It deleted the job during the run, for
// example a database browser query whose caller left, or a workspace delete:
// the job's outcome is no longer wanted, so this is not a runner failure.
func IsJobGone(err error) bool {
	statusErr, ok := errors.AsType[*StatusError](err)
	return ok && statusErr.StatusCode == http.StatusNotFound && statusErr.Code == "RUNNER_JOB_NOT_FOUND"
}

// AreEventsRefused reports whether the control plane refused progress events
// because of the job and not of the events: the runner no longer holds the job, for
// example after a member stopped the run. A heartbeat then tells for certain.
func AreEventsRefused(err error) bool {
	statusErr, ok := errors.AsType[*StatusError](err)
	return ok && (statusErr.StatusCode == http.StatusUnauthorized ||
		statusErr.Code == "RUNNER_JOB_EVENT_REJECTED" || IsJobGone(err))
}

// IsJobTokenRefused reports whether the control plane no longer takes the token of
// the job (401 INVALID_JOB_TOKEN): it ended the run, for example because a member
// stopped it.
func IsJobTokenRefused(err error) bool {
	statusErr, ok := errors.AsType[*StatusError](err)
	return ok && statusErr.StatusCode == http.StatusUnauthorized && statusErr.Code == "INVALID_JOB_TOKEN"
}

// IsRunOver reports whether the control plane answered a call with a job token
// that the job or its token is no longer known: a 404 with an API code, or a 401.
// It deleted an unrecorded run, and no later call can bring the run back.
func IsRunOver(err error) bool {
	statusErr, ok := errors.AsType[*StatusError](err)
	return ok && (statusErr.StatusCode == http.StatusUnauthorized ||
		statusErr.StatusCode == http.StatusNotFound && statusErr.Code != "")
}

// IsTransient reports whether err is a control-plane failure expected to clear on
// retry: a 5xx, 429 or edge 404 status, a network error, or a request deadline. A
// control plane redeploy produces these for a few seconds; the edge 404 is the
// proxy answering while it reroutes, so its body has no API error code. A 404
// with a code, such as RUNNER_JOB_NOT_FOUND after a workspace delete, is the API
// saying the job is gone, and no retry can change that. Callers escalate a
// transient failure that persists.
func IsTransient(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	if statusErr, ok := errors.AsType[*StatusError](err); ok {
		return statusErr.StatusCode >= http.StatusInternalServerError ||
			statusErr.StatusCode == http.StatusTooManyRequests ||
			(statusErr.StatusCode == http.StatusNotFound && statusErr.Code == "")
	}
	if _, ok := errors.AsType[net.Error](err); ok {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, errNoAnswer) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF)
}
