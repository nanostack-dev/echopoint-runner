package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	defaultWebhookWaitTimeoutMs = 30000
	webhookWaitPollInterval     = 250 * time.Millisecond
	webhookRequestsURLInputKey  = "webhook.requests_url"
	webhookRecentRequestsKept   = 5
	headersCapability           = "headers"
	queryParamsCapability       = "query_params"
	minWaitPollTimeout          = time.Second
	maxWaitPollTimeout          = 5 * time.Second
	waitPollsPerTimeout         = 4
)

// boundedPoll bounds each poll of a webhook or email wait to a quarter of the
// wait's timeout, between 1 s and 5 s. A poll is a small GET to the control
// plane that answers in milliseconds. One that hangs (an ingress connection
// dropped mid-request) is abandoned and the next poll sent, instead of holding
// the wait until its own timeout and failing a wait whose events had arrived.
// fetch reads its whole answer before it returns.
func boundedPoll[T any](
	waitTimeout time.Duration, fetch func(context.Context) (T, error),
) func(context.Context) (T, error) {
	bound := min(max(waitTimeout/waitPollsPerTimeout, minWaitPollTimeout), maxWaitPollTimeout)
	return func(ctx context.Context) (T, error) {
		pollCtx, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		return fetch(pollCtx)
	}
}

// WebhookWaitData configures a wait on the webhook requests captured for this execution.
// With Expect, the wait checks a set of named events instead of taking the first match.
type WebhookWaitData struct {
	TimeoutMs int                  `json:"timeout_ms"`
	SettleMs  int                  `json:"settle_ms"`
	Expect    []WebhookExpectation `json:"expect,omitempty"`
}

// WebhookWaitNode polls GET webhook.requests_url with the job token until a stored
// request passes the node's assertions. Authors never set a history URL or key.
type WebhookWaitNode struct {
	BaseNode

	Data WebhookWaitData `json:"data"`
}

// AsWebhookWaitNode safely casts an AnyNode to a WebhookWaitNode.
func AsWebhookWaitNode(n AnyNode) (*WebhookWaitNode, bool) {
	typed, ok := n.(*WebhookWaitNode)
	return typed, ok
}

func (n *WebhookWaitNode) GetData() WebhookWaitData {
	return n.Data
}

func (n *WebhookWaitNode) InputSchema() []string {
	return []string{}
}

func (n *WebhookWaitNode) OutputSchema() []string {
	if len(n.Data.Expect) > 0 {
		return []string{outputReceived}
	}
	return []string{"id", "method", "headers", "query", capabilityBody, outputReceivedAt}
}

func (n *WebhookWaitNode) timeoutMs() int {
	if n.Data.TimeoutMs <= 0 {
		return defaultWebhookWaitTimeoutMs
	}
	return n.Data.TimeoutMs
}

// ResolvedReferences names the {{refs}} in assertion values. The wait resolves
// them itself from completed outputs, so a final check that runs after a failed
// branch still evaluates every group whose references exist.
func (n *WebhookWaitNode) ResolvedReferences() []string {
	return waitReferences(n.GetAssertions(), n.Data.Expect)
}

// waitReferences names the {{refs}} in the values that a wait's own assertions
// and its expected events compare with.
func waitReferences(assertions []CompositeAssertion, expectations []WebhookExpectation) []string {
	values := make([]any, 0, len(assertions))
	for _, assertion := range assertions {
		values = append(values, assertion.ExpectedValue)
	}
	for _, expectation := range expectations {
		for _, assertion := range expectation.Assertions {
			values = append(values, assertion.ExpectedValue)
		}
	}
	return (&SchemaInference{}).ExtractTemplateVariables(values)
}

func (n *WebhookWaitNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	if len(n.Data.Expect) > 0 {
		return n.executeExpectations(ctx)
	}
	startTime := time.Now()
	requestsURL, token, err := n.waitInputs(ctx)
	if err != nil {
		return n.errorResult(ctx.Inputs, err, startTime, nil), err
	}
	assertions, unresolved := resolveAssertionTemplates(ctx, n.GetAssertions())
	if len(unresolved) > 0 {
		err = unresolvedReferencesError(unresolved)
		return n.errorResult(ctx.Inputs, err, startTime, nil), err
	}

	waitCtx, cancel := context.WithTimeout(ctx.Context(), time.Duration(n.timeoutMs())*time.Millisecond)
	defer cancel()

	item, results, seen, waitErr := n.pollWebhookRequests(waitCtx, requestsURL, token, assertions)
	if waitErr != nil {
		failed := n.errorResult(ctx.Inputs, waitErr, startTime, results)
		failed.RecentRequests = recentRequestOutputs(seen)
		return failed, waitErr
	}
	return n.successResult(ctx.Inputs, item, results, startTime), nil
}

func (n *WebhookWaitNode) waitInputs(ctx spi.ExecutionContext) (string, string, error) {
	if len(n.GetAssertions()) == 0 && len(n.Data.Expect) == 0 {
		return "", "", spi.NewUserError(
			"WEBHOOK_WAIT_FAILED",
			"webhook wait requires at least one assertion",
			nil,
		)
	}
	requestsURL := lookupFlowInput(ctx, webhookRequestsURLInputKey)
	token, hasToken := spi.JobTokenFromContext(ctx.Context())
	if requestsURL == "" || !hasToken {
		return "", "", spi.NewUserError(
			"WEBHOOK_WAIT_FAILED",
			"a webhook wait needs webhook.requests_url and the job token of a claimed job",
			nil,
		)
	}
	return requestsURL, token, nil
}

func (n *WebhookWaitNode) pollWebhookRequests(
	waitCtx context.Context,
	requestsURL, token string,
	assertions []CompositeAssertion,
) (capturedRequest, []spi.AssertionResult, []capturedRequest, error) {
	client := nodeHTTPClient()
	poll := boundedPoll(time.Duration(n.timeoutMs())*time.Millisecond,
		func(ctx context.Context) ([]capturedRequest, error) {
			return n.fetchWebhookRequests(ctx, client, requestsURL, token)
		})
	var last []spi.AssertionResult
	var seen []capturedRequest
	for {
		if err := waitCtx.Err(); err != nil {
			return capturedRequest{}, last, seen, webhookWaitTimeout(err)
		}
		items, fetchErr := poll(waitCtx)
		if fetchErr != nil {
			if waitCtx.Err() != nil {
				return capturedRequest{}, last, seen, webhookWaitTimeout(waitCtx.Err())
			}
			if webhookRequestsFetchFatal(fetchErr) {
				return capturedRequest{}, last, seen, fetchErr
			}
		} else if item, results, ok := firstMatchingWebhookRequest(assertions, items); ok {
			return item, results, nil, nil
		} else {
			last = results
			seen = items
		}
		if sleepErr := sleepCtx(waitCtx, webhookWaitPollInterval); sleepErr != nil {
			return capturedRequest{}, last, seen, webhookWaitTimeout(sleepErr)
		}
	}
}

// recentRequestOutputs keeps the newest requests a failed wait saw. The control
// plane deletes the run webhook when the run ends, so this is the only record of
// what arrived and did not match.
func recentRequestOutputs(seen []capturedRequest) []map[string]any {
	if len(seen) == 0 {
		return nil
	}
	newest := seen[max(0, len(seen)-webhookRecentRequestsKept):]
	outputs := make([]map[string]any, 0, len(newest))
	for _, item := range newest {
		outputs = append(outputs, item.outputs())
	}
	return outputs
}

func firstMatchingWebhookRequest(
	assertions []CompositeAssertion, items []capturedRequest,
) (capturedRequest, []spi.AssertionResult, bool) {
	var last []spi.AssertionResult
	for _, item := range items {
		results, assertErr := EvaluateAssertions(
			assertions, item.assertionContext(),
		)
		last = results
		if assertErr == nil {
			return item, results, true
		}
	}
	return capturedRequest{}, last, false
}

func webhookWaitTimeout(err error) error {
	return spi.NewUserError(
		"WEBHOOK_WAIT_TIMEOUT",
		"webhook wait timed out without a matching request",
		err,
	)
}

func (n *WebhookWaitNode) fetchWebhookRequests(
	ctx context.Context, client *http.Client, requestsURL, token string,
) ([]capturedRequest, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, requestsURL, nil)
	if err != nil {
		return nil, spi.NewUserError("WEBHOOK_WAIT_FAILED", "could not build the webhook requests request", err)
	}
	req.Header.Set("X-Job-Token", token)
	req.Header.Set("Accept", "application/json")
	spi.TraceContextFromContext(ctx).SetHeaders(req.Header)

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("webhook requests get: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("webhook requests read: %w", err)
	}

	switch resp.StatusCode {
	case http.StatusOK:
		var list webhookRequestList
		if unmarshalErr := json.Unmarshal(raw, &list); unmarshalErr != nil {
			return nil, spi.NewUserError(
				"WEBHOOK_WAIT_FAILED",
				"webhook requests response is not valid JSON",
				unmarshalErr,
			)
		}
		return list.Items, nil
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, spi.NewUserError("WEBHOOK_WAIT_FAILED", "the job token was rejected", nil)
	case http.StatusNotFound:
		return nil, spi.NewUserError("WEBHOOK_WAIT_FAILED", "execution webhook requests were not found", nil)
	default:
		return nil, fmt.Errorf("webhook requests get status %d", resp.StatusCode)
	}
}

func (n *WebhookWaitNode) successResult(
	inputs map[string]any,
	item capturedRequest,
	assertionResults []spi.AssertionResult,
	startedAt time.Time,
) *WebhookWaitExecutionResult {
	result := &WebhookWaitExecutionResult{
		NodeID:           n.GetID(),
		DisplayName:      n.GetDisplayName(),
		NodeType:         spi.KindWebhookWait,
		Inputs:           inputs,
		Outputs:          item.outputs(),
		AssertionResults: assertionResults,
		ExecutedAt:       time.Now(),
		DurationMs:       time.Since(startedAt).Milliseconds(),
	}
	log.Info().
		Str("nodeID", n.GetID()).
		Str("requestID", item.ID).
		Int64("durationMs", result.DurationMs).
		Msg("Webhook wait matched a request")
	return result
}

func (n *WebhookWaitNode) errorResult(
	inputs map[string]any,
	err error,
	startedAt time.Time,
	assertionResults []spi.AssertionResult,
) *WebhookWaitExecutionResult {
	errMsg := err.Error()
	errCode := spi.ErrorCode(err)
	if errCode == "" {
		errCode = "WEBHOOK_WAIT_FAILED"
	}
	return &WebhookWaitExecutionResult{
		NodeID:           n.GetID(),
		DisplayName:      n.GetDisplayName(),
		NodeType:         spi.KindWebhookWait,
		Inputs:           inputs,
		Error:            err,
		ErrorMsg:         &errMsg,
		ErrorCode:        &errCode,
		AssertionResults: assertionResults,
		ExecutedAt:       time.Now(),
		DurationMs:       time.Since(startedAt).Milliseconds(),
	}
}

func lookupFlowInput(ctx spi.ExecutionContext, key string) string {
	text, _ := ctx.FlowInputs[key].(string)
	return text
}

func webhookRequestsFetchFatal(err error) bool {
	_, ok := spi.AsUserError(err)
	return ok
}

type webhookRequestList struct {
	Items []capturedRequest `json:"items"`
}

type capturedRequest struct {
	ID          string            `json:"id"`
	Method      string            `json:"method"`
	Headers     map[string]string `json:"headers"`
	QueryParams map[string]string `json:"query_params"`
	Body        *string           `json:"body"`
	ReceivedAt  time.Time         `json:"received_at"`
}

func (item capturedRequest) eventID() string {
	return item.ID
}

func (item capturedRequest) assertionValue() any {
	if item.Body == nil || *item.Body == "" {
		return map[string]any{}
	}
	var parsed any
	if err := json.Unmarshal([]byte(*item.Body), &parsed); err == nil {
		return parsed
	}
	return *item.Body
}

func (item capturedRequest) outputs() map[string]any {
	headers := item.Headers
	if headers == nil {
		headers = map[string]string{}
	}
	query := item.QueryParams
	if query == nil {
		query = map[string]string{}
	}
	receivedAt := ""
	if !item.ReceivedAt.IsZero() {
		receivedAt = item.ReceivedAt.UTC().Format(time.RFC3339Nano)
	}
	return map[string]any{
		"id":          item.ID,
		"method":      item.Method,
		"headers":     headers,
		"query":       query,
		"body":        item.assertionValue(),
		"received_at": receivedAt,
	}
}

// assertionContext lets the node's assertions read the captured request the
// way a request node reads a response: jsonPath, xmlPath and body see the
// body, header sees the request headers, queryParam sees the query string.
// String operators on body compare the body as received. A webhook has no
// status code.
func (item capturedRequest) assertionContext() extractors.ResponseContext {
	headers := make(http.Header, len(item.Headers))
	for name, value := range item.Headers {
		headers.Set(name, value)
	}
	var rawBody []byte
	if item.Body != nil && *item.Body != "" {
		rawBody = []byte(*item.Body)
	}
	return capturedRequestContext{
		body:        extractors.NewValueResponseContext(item.assertionValue()),
		rawBody:     rawBody,
		headers:     headers,
		queryParams: item.QueryParams,
	}
}

type capturedRequestContext struct {
	body        extractors.ResponseContext
	rawBody     []byte
	headers     http.Header
	queryParams map[string]string
}

func (c capturedRequestContext) HasCapability(capability string) bool {
	if capability == headersCapability || capability == queryParamsCapability {
		return true
	}
	return c.body.HasCapability(capability)
}

func (c capturedRequestContext) GetHeader(key string) string {
	return c.headers.Get(key)
}

func (c capturedRequestContext) Headers() http.Header {
	return c.headers
}

func (c capturedRequestContext) GetQueryParam(name string) (string, bool) {
	value, found := c.queryParams[name]
	return value, found
}

func (c capturedRequestContext) GetParsedBody() any {
	reader, isReader := c.body.(extractors.ParsedBodyReader)
	if !isReader {
		return nil
	}
	return reader.GetParsedBody()
}

func (c capturedRequestContext) GetRawBody() []byte {
	if c.rawBody != nil {
		return c.rawBody
	}
	reader, isReader := c.body.(extractors.ParsedBodyReader)
	if !isReader {
		return nil
	}
	return reader.GetRawBody()
}
