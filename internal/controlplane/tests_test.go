package controlplane_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	testsJobToken = "job-token-must-never-be-reported"
	testsPath     = "/runner/jobs/job/tests/step"
	passedTests   = `{"node_id":"step","status":"passed","total":1,"passed":1,"failed":0,"tests":[]}`
	runningTests  = `{"node_id":"step","status":"running","total":1,"passed":0,"failed":0,"tests":[]}`
)

// testsServer gives each call the next of its answers, and the last one again after that.
type testsServer struct {
	*httptest.Server

	answers []http.HandlerFunc
	mu      sync.Mutex
	calls   []string
	headers []http.Header
}

func (s *testsServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	answer := s.answers[min(len(s.calls), len(s.answers)-1)]
	s.calls = append(s.calls, r.Method+" "+r.URL.Path)
	s.headers = append(s.headers, r.Header.Clone())
	s.mu.Unlock()
	answer(w, r)
}

func (s *testsServer) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.calls...)
}

func answer(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

// cutBefore ends the connection, or the stream over HTTP/2, before the answer.
func cutBefore(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }

// cutDuring ends it after half of the answer.
func cutDuring(w http.ResponseWriter, _ *http.Request) {
	_, _ = w.Write([]byte(passedTests[:len(passedTests)/2]))
	_ = http.NewResponseController(w).Flush()
	panic(http.ErrAbortHandler)
}

// newTestsServer starts a server and a self-hosted client of it, over HTTP/1.1 or HTTP/2.
func newTestsServer(
	t *testing.T, useHTTP2 bool, answers ...http.HandlerFunc,
) (*testsServer, *controlplane.Client) {
	t.Helper()
	server := &testsServer{answers: answers}
	server.Server = httptest.NewUnstartedServer(server)
	server.Config.ErrorLog = nil
	server.EnableHTTP2 = useHTTP2
	if useHTTP2 {
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	client := controlplane.NewRunnerClient(controlplane.Config{
		BaseURL: server.URL, OrganizationID: "org", RunnerAPIKey: "runner-key", RequestTimeout: 5 * time.Second,
	})
	if useHTTP2 {
		transport, ok := server.Client().Transport.(*http.Transport)
		require.True(t, ok)
		controlplane.SetLiveness(
			client,
			controlplane.Liveness{DialTimeout: time.Second},
			transport.TLSClientConfig.Clone(),
		)
	}
	controlplane.SetBackoff(client, controlplane.Backoff{Initial: time.Millisecond})
	return server, client
}

func overBothProtocols(t *testing.T, run func(t *testing.T, useHTTP2 bool)) {
	t.Helper()
	t.Run("HTTP/1.1", func(t *testing.T) { run(t, false) })
	t.Run("HTTP/2", func(t *testing.T) { run(t, true) })
}

func testsCallContext(t *testing.T) context.Context {
	t.Helper()
	return spi.WithTraceContext(spi.WithJobToken(t.Context(), testsJobToken), spi.TraceContext{
		Traceparent: "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01",
	})
}

// runStep runs a run_tests node with client, as a run does.
func runStep(t *testing.T, server *testsServer, client *controlplane.Client) (spi.AnyResult, error) {
	t.Helper()
	step, err := node.UnmarshalNode([]byte(
		`{"id":"step","type":"run_tests","display_name":"Run tests","data":{"timeout_ms":20000}}`))
	require.NoError(t, err)
	return step.Execute(spi.ExecutionContext{
		Ctx:        node.WithTestBatches(testsCallContext(t), client),
		FlowInputs: map[string]any{"run_tests.url": server.URL + "/runner/jobs/job/tests"},
	})
}

func TestStartTestsRepeatsAfterALostAnswer(t *testing.T) {
	overBothProtocols(t, func(t *testing.T, useHTTP2 bool) {
		server, client := newTestsServer(t, useHTTP2, cutBefore, cutDuring, answer(http.StatusOK, passedTests))
		batch, err := client.StartTests(testsCallContext(t), server.URL+testsPath)
		require.NoError(t, err)
		assert.Equal(t, "passed", batch.Status)
		for _, call := range server.seen() {
			assert.Equal(t, "PUT "+testsPath, call)
		}
		assert.GreaterOrEqual(t, len(server.seen()), 3)
	})
}

func TestRunTestsWaitsThroughAnOutageOfEchopoint(t *testing.T) {
	overBothProtocols(t, func(t *testing.T, useHTTP2 bool) {
		t.Parallel()
		server, client := newTestsServer(t, useHTTP2,
			answer(http.StatusOK, runningTests),
			answer(http.StatusBadGateway, "<html>bad gateway</html>"),
			cutBefore, cutDuring,
			answer(http.StatusNotFound, "no route"),
			answer(http.StatusTooManyRequests, ""),
			answer(http.StatusOK, passedTests),
		)
		_, err := runStep(t, server, client)
		require.NoError(t, err)
		for i, call := range server.seen() {
			method := http.MethodGet
			if i == 0 {
				method = http.MethodPut
			}
			assert.Equal(t, method+" "+testsPath, call)
		}
	})
}

func TestTestsCallsCarryTheJobTokenAndNotTheAPIKey(t *testing.T) {
	server, client := newTestsServer(t, false, answer(http.StatusOK, passedTests))
	for method, call := range map[string]func(context.Context, string) (node.TestBatch, error){
		http.MethodPut: client.StartTests, http.MethodGet: client.ReadTests, http.MethodDelete: client.StopTests,
	} {
		_, err := call(testsCallContext(t), server.URL+testsPath)
		require.NoError(t, err)
		calls := server.seen()
		assert.Equal(t, method+" "+testsPath, calls[len(calls)-1])
	}
	for _, header := range server.headers {
		assert.Equal(t, testsJobToken, header.Get("X-Job-Token"))
		assert.NotEmpty(t, header.Get("Traceparent"))
		assert.Empty(t, header.Get("X-Api-Key"))
	}
}

func refusal(t *testing.T, status int, code, message string) http.HandlerFunc {
	t.Helper()
	body, err := json.Marshal(map[string]any{"errors": []any{map[string]any{"code": code, "message": message}}})
	require.NoError(t, err)
	return answer(status, string(body))
}

func TestTestsRefusalKeepsItsCode(t *testing.T) {
	tests := []struct {
		name, code, message string
		answer              http.HandlerFunc
	}{
		{"conflict", "TESTS_LIMIT", "31 tests, 20 allowed",
			refusal(t, http.StatusConflict, "TESTS_LIMIT", "31 tests, 20 allowed")},
		{"no message", "TESTS_NO_RUNNER", "Echopoint refused to run the tests",
			refusal(t, http.StatusConflict, "TESTS_NO_RUNNER", "")},
		{"a long message", "TESTS_LIMIT", strings.Repeat("é", 512) + "…",
			refusal(t, http.StatusConflict, "TESTS_LIMIT", strings.Repeat("é", 5000))},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, client := newTestsServer(t, false, test.answer)
			result, err := runStep(t, server, client)
			userErr, ok := spi.AsUserError(err)
			require.True(t, ok, err)
			assert.Equal(t, test.code, userErr.Code)
			assert.Equal(t, test.message, userErr.Message)
			assert.Equal(t, []string{"PUT " + testsPath}, server.seen(), "a refusal is not repeated")
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			assert.Contains(t, string(raw), `"error_code":"`+test.code+`"`)
		})
	}
}

// An answer that is no refusal and no batch ends the step at once, and its text never holds the
// token, the address or the body.
func TestTestsFaultsSayNothingSecret(t *testing.T) {
	const proxyPage = "<html>page of a proxy</html>"
	tests := []struct {
		name, message string
		answer        http.HandlerFunc
	}{
		{"proxy refusal", "control plane error (403): Forbidden", answer(http.StatusForbidden, proxyPage)},
		{"bad request", "control plane error (400): VALIDATION_ERROR: éé",
			refusal(t, http.StatusBadRequest, "VALIDATION_ERROR", strings.Repeat("é", 5000))},
		{"no JSON", "decode the tests", answer(http.StatusOK, proxyPage)},
		{"too large", "the answer is larger than 4194304 bytes",
			answer(http.StatusOK, `{"status":"`+strings.Repeat("a", 5<<20)+`"}`)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server, client := newTestsServer(t, false, test.answer)
			result, err := runStep(t, server, client)
			require.ErrorContains(t, err, test.message)
			_, isUserError := spi.AsUserError(err)
			assert.False(t, isUserError, "it is a fault of the two programs")
			raw, marshalErr := json.Marshal(result)
			require.NoError(t, marshalErr)
			for _, text := range []string{err.Error(), string(raw)} {
				assert.NotContains(t, text, testsJobToken)
				assert.NotContains(t, text, server.URL)
				assert.NotContains(t, text, proxyPage)
				assert.Less(t, len(text), 3000)
			}
			assert.Equal(t, []string{"PUT " + testsPath, "DELETE " + testsPath}, server.seen())
		})
	}
	t.Run("no server", func(t *testing.T) {
		server, client := newTestsServer(t, false, answer(http.StatusOK, passedTests))
		server.Close()
		ctx, cancel := context.WithTimeout(testsCallContext(t), 50*time.Millisecond)
		defer cancel()
		_, err := client.ReadTests(ctx, server.URL+testsPath)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), testsPath)
		assert.NotContains(t, err.Error(), testsJobToken)
	})
}

func TestTestsCallsWaitAsLongAsTheAnswerAsks(t *testing.T) {
	t.Parallel()
	for name, value := range map[string]func() string{
		"seconds": func() string { return "1" },
		// A date has whole seconds, so 2 s from now is more than 1 s away.
		"date": func() string { return time.Now().Add(2 * time.Second).UTC().Format(http.TimeFormat) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, client := newTestsServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", value())
				w.WriteHeader(http.StatusServiceUnavailable)
			}, answer(http.StatusOK, passedTests))
			started := time.Now()
			_, err := client.ReadTests(testsCallContext(t), server.URL+testsPath)
			require.NoError(t, err)
			assert.GreaterOrEqual(t, time.Since(started), 990*time.Millisecond)
			assert.Len(t, server.seen(), 2)
		})
	}
	for _, value := range []string{"", "soon", "-5", "1099511627776"} {
		t.Run("not "+value, func(t *testing.T) {
			t.Parallel()
			server, client := newTestsServer(t, false, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Retry-After", value)
				w.WriteHeader(http.StatusServiceUnavailable)
			}, answer(http.StatusOK, passedTests))
			ctx, cancel := context.WithTimeout(testsCallContext(t), 2*time.Second)
			defer cancel()
			_, err := client.ReadTests(ctx, server.URL+testsPath)
			require.NoError(t, err)
		})
	}
}
