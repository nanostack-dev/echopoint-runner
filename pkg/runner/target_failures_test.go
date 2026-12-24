package runner_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const targetToken = "tok-in-the-query"

// cutConnection answers with raw and closes the connection.
func cutConnection(t *testing.T, raw string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("the test server cannot be hijacked")
			return
		}
		connection, _, err := hijacker.Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = connection.Write([]byte(raw))
		_ = connection.Close()
	}
}

func refusedAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	return "http://" + listener.Addr().String()
}

// A target that cannot be reached, or breaks its answer, fails the step with a
// stable code and never passes. The query string stays out of the messages: a
// caller often carries a token there without declaring it secret.
func TestRequestStepFailsWhenItsTargetBreaks(t *testing.T) {
	t.Parallel()
	tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(tlsServer.Close)
	serve := func(handler http.HandlerFunc) string {
		server := httptest.NewServer(handler)
		t.Cleanup(server.Close)
		return server.URL
	}
	tests := map[string]struct{ url, code string }{
		"unknown host":       {"http://no-such-host.invalid", "DNS_RESOLUTION_FAILED"},
		"connection refused": {refusedAddress(t), "CONNECTION_REFUSED"},
		"untrusted TLS":      {tlsServer.URL, "TLS_ERROR"},
		"silent": {
			serve(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }),
			"REQUEST_TIMEOUT",
		},
		"cut before a status": {serve(cutConnection(t, "")), "CONNECTION_FAILED"},
		"cut inside the body": {
			serve(cutConnection(t, "HTTP/1.1 200 OK\r\nContent-Length: 100\r\n\r\n{\"id\":")), "REQUEST_FAILED",
		},
		"truncated gzip": {
			serve(
				cutConnection(
					t,
					"HTTP/1.1 200 OK\r\nContent-Encoding: gzip\r\nContent-Length: 4\r\n\r\n\x1f\x8b\x08\x00",
				),
			),
			"REQUEST_FAILED",
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			timeout := 10_000
			if test.code == "REQUEST_TIMEOUT" {
				timeout = 300
			}
			observer := &finishedSteps{}
			parsed, err := flow.ParseFromJSON(fmt.Appendf(nil, `{"name":"broken target","version":"1.0","edges":[],
				"nodes":[{"id":"call","display_name":"Call","type":"request",
				"data":{"method":"GET","url":"%s/x?token=%s","timeout":%d}}]}`, test.url, targetToken, timeout))
			require.NoError(t, err)

			result, err := runner.Run(*parsed, nil, runner.WithObserver(observer))

			require.Error(t, err)
			require.False(t, result.Success)
			assert.Equal(t, test.code, spi.ErrorCode(err))
			assert.NotContains(t, err.Error(), targetToken)
			call, ok := spi.As[*node.RequestExecutionResult](observer.results["call"])
			require.True(t, ok)
			require.NotNil(t, call.ErrorMsg)
			assert.NotContains(t, *call.ErrorMsg, targetToken)
		})
	}
}

// An answer that is not what it claims to be still ends in a result a
// transport can encode, and a check on it fails.
func TestRequestStepReportsAnUnreadableBody(t *testing.T) {
	bodies := map[string]string{
		"invalid JSON":   `{"id": `,
		"not UTF-8":      "\xff\xfe{\"id\":1}",
		"NUL bytes":      "a\x00b",
		"empty":          "",
		"number too big": `{"id": 1e999}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			t.Cleanup(server.Close)
			parsed, err := flow.ParseFromJSON([]byte(`{"name":"unreadable","version":"1.0","edges":[],"nodes":[{
				"id":"call","display_name":"Call","type":"request","data":{"method":"GET","url":"` + server.URL + `","timeout":5000},
				"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.id"},
					"operator_type":"equals","operator_data":{"value":1}}]}]}`))
			require.NoError(t, err)

			result, err := runner.Run(*parsed, nil)

			require.Error(t, err)
			require.False(t, result.Success)
			assert.Equal(t, "ASSERTION_FAILED", spi.ErrorCode(err))
			_, err = json.Marshal(result)
			require.NoError(t, err)
		})
	}
}

// Bytes a command prints that are not text must not break the report.
func TestBashStepReportsOutputThatIsNotText(t *testing.T) {
	parsed, err := flow.ParseFromJSON([]byte(`{"name":"binary","version":"1.0","edges":[],"nodes":[{
		"id":"print","display_name":"Print","type":"bash","data":{"command":"printf 'a\\377b\\000c'; exit 7"}}]}`))
	require.NoError(t, err)

	result, err := runner.Run(*parsed, nil, runner.WithBashEnabled(true))

	require.Error(t, err)
	assert.Equal(t, "BASH_EXIT_NONZERO", spi.ErrorCode(err))
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	assert.True(t, json.Valid(encoded))
	assert.Contains(t, string(encoded), `"exit_code":7`)
}
