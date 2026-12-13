package node

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// ClassifyRequestErrorForTest exposes the unexported transport-error classifier
// so black-box tests can verify the user-facing code and message.
func ClassifyRequestErrorForTest(rawURL string, err error) *spi.UserError {
	return classifyRequestError(rawURL, err)
}

// RunAssertionsForTest exposes the unexported runAssertions so tests can verify
// that every assertion outcome is recorded.
func RunAssertionsForTest(
	n *RequestNode, ctx extractors.ResponseContext,
) ([]spi.AssertionResult, error) {
	return n.runAssertions(ctx)
}

// ProcessResponseForTest exposes the unexported processResponse so tests can
// exercise the assert -> extract -> validate -> build path without HTTP.
func ProcessResponseForTest(
	n *RequestNode,
	inputs map[string]any,
	url string,
	headers map[string]string,
	body any,
	resp *http.Response,
	respBody []byte,
	startTime time.Time,
) (spi.AnyResult, error) {
	return n.processResponse(inputs, requestExchange{
		URL: url, Headers: headers, Body: body, Response: resp, ResponseBody: respBody,
	}, startTime)
}

func PrepareRequestForTest(
	n *RequestNode,
	inputs map[string]any,
) (string, map[string]string, any, error) {
	exchange, err := n.prepareRequest(inputs)
	return exchange.URL, exchange.Headers, exchange.Body, err
}

func WebhookWaitTimeoutMsForTest(n *WebhookWaitNode) int {
	return n.timeoutMs()
}

func EmailWaitTimeoutMsForTest(n *EmailWaitNode) int {
	return n.timeoutMs()
}

func CreateResponseBackedErrorResultForTest(
	n *RequestNode,
	inputs map[string]any,
	url string,
	headers map[string]string,
	body any,
	resp *http.Response,
	respBody []byte,
	parsedBody any,
	err error,
	duration time.Duration,
) spi.AnyResult {
	return n.createResponseBackedErrorResult(
		inputs, requestExchange{
			URL: url, Headers: headers, Body: body, Response: resp, ResponseBody: respBody, ParsedBody: parsedBody,
		}, nil, err, duration,
	)
}

// RecordingClientForTest exposes the HTTP call recording client.
func RecordingClientForTest(nodeID, urlTemplate string) *http.Client {
	return recordingClient(nodeID, urlTemplate, false)
}

// HoldResponseBudgetForTest reserves n budget bytes, as a response body being
// read would, and returns what gives them back.
func HoldResponseBudgetForTest(budget *ResponseBudget, n int64) func() {
	if err := budget.acquire(context.Background(), n); err != nil {
		panic(err)
	}
	return func() { budget.release(n) }
}

// SanitizeDatabaseTextForTest runs the database nodes' sanitizer for the
// connection URL rawURL over text.
func SanitizeDatabaseTextForTest(rawURL, text string) string {
	return newDatabaseSecrets(rawURL).sanitize(text)
}

// ClassifyPostgresConnectErrorForTest exposes the classifier of a failure
// before the statement was sent.
func ClassifyPostgresConnectErrorForTest(err error, timedOut bool, rawURL string) *spi.UserError {
	return classifyPostgresConnectError(err, timedOut, newDatabaseSecrets(rawURL))
}

// ClassifyPostgresStatementErrorForTest exposes the classifier of a failure
// after the statement was sent.
func ClassifyPostgresStatementErrorForTest(err error, timedOut, closed bool, rawURL string) *spi.UserError {
	return classifyPostgresStatementError(
		err, postgresPhase{timedOut: timedOut, connectionClosed: closed}, newDatabaseSecrets(rawURL),
	)
}

// ClassifyRedisErrorForTest exposes the classifier of a failure after the
// command was sent.
func ClassifyRedisErrorForTest(err error, timedOut bool, rawURL string) *spi.UserError {
	return classifyRedisError(err, timedOut, newDatabaseSecrets(rawURL))
}

// PostgresValueForTest exposes the conversion of a decoded column value.
func PostgresValueForTest(value any) any {
	return postgresValue(value)
}

// PostgresParamForTest exposes the preparation of a resolved param.
func PostgresParamForTest(value any) any {
	return postgresParam(value)
}

// RedisReplyForTest exposes the conversion of a reply.
func RedisReplyForTest(reply any) any {
	return redisReply(reply)
}

// TargetHTTPClientForTest exposes the client a request step uses for its target.
func TargetHTTPClientForTest(nodeID, urlTemplate string) *http.Client {
	return recordingClient(nodeID, urlTemplate, false)
}

// BareTargetHTTPClientForTest exposes targetHTTPClient without call recording.
func BareTargetHTTPClientForTest() *http.Client { return targetHTTPClient() }

// ControlPlaneHTTPClientForTest exposes the client the wait steps poll Echopoint with.
func ControlPlaneHTTPClientForTest() *http.Client { return nodeHTTPClient() }

// DatabaseDialForTest dials as a postgres or redis step does.
func DatabaseDialForTest(ctx context.Context, timeout time.Duration, network, addr string) (net.Conn, error) {
	return databaseDialer(timeout)(ctx, network, addr)
}
