package node

import (
	"context"
	"net"
	"net/http"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// ClassifyRequestErrorForTest exposes the unexported transport-error classifier
// so black-box tests can verify the user-facing code and message.
func ClassifyRequestErrorForTest(rawURL string, err error) *spi.UserError {
	return classifyRequestError(rawURL, err)
}

func PrepareRequestForTest(
	n *RequestNode,
	inputs map[string]any,
) (string, map[string]string, any, error) {
	exchange, err := n.prepareRequest(spi.ExecutionContext{Inputs: inputs})
	return exchange.URL, exchange.Headers, exchange.Body, err
}

func WebhookWaitTimeoutMsForTest(n *WebhookWaitNode) int {
	return n.timeoutMs()
}

func EmailWaitTimeoutMsForTest(n *EmailWaitNode) int {
	return n.timeoutMs()
}

// RecordingClientForTest exposes the HTTP call recording client.
func RecordingClientForTest(nodeID, urlTemplate string) *http.Client {
	return recordingClient(nodeID, urlTemplate, false, false)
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

// BareTargetHTTPClientForTest exposes targetHTTPClient without call recording.
func BareTargetHTTPClientForTest() *http.Client { return targetHTTPClient(false) }

// ControlPlaneHTTPClientForTest exposes the client the wait steps poll Echopoint with.
func ControlPlaneHTTPClientForTest() *http.Client { return nodeHTTPClient() }

// DatabaseDialForTest dials as a postgres or redis step does.
func DatabaseDialForTest(ctx context.Context, timeout time.Duration, network, addr string) (net.Conn, error) {
	return databaseDialer(timeout)(ctx, network, addr)
}

// BrowserHostWithMaxVideoForTest is host with another limit for a video.
func BrowserHostWithMaxVideoForTest(host *BrowserHost, limit int64) *BrowserHost {
	limited := &BrowserHost{
		options: host.options, slots: host.slots, network: host.network, maxVideoBytes: limit,
		startTimeout: host.startTimeout, endGrace: host.endGrace, connect: host.connect,
	}
	limited.version.Store(host.version.Load())
	return limited
}

// SetBrowserLimitsForTest changes how long Chromium, and then its page, may take to start, and how
// long after their timeout the steps of host may be busy.
func SetBrowserLimitsForTest(host *BrowserHost, start, grace time.Duration) {
	host.startTimeout, host.endGrace = start, grace
}

// RedirectBrowserForTest connects host to another address when a page asks for one of sites, such
// as "shop.localhost:80", without a check. Every other address takes the way that it takes on a runner.
func RedirectBrowserForTest(host *BrowserHost, sites map[string]string) {
	host.connect = func(ctx context.Context, network, addr string) (net.Conn, error) {
		if to, known := sites[addr]; known {
			return (&net.Dialer{}).DialContext(ctx, network, to)
		}
		return host.dialChecked(ctx, network, addr)
	}
}
