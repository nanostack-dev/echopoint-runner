package runner_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Assertions run once per event, so a silent stream used to pass every one of
// them without checking anything.
func TestSseStepWithAssertionsAndNoEvent(t *testing.T) {
	const assertions = `,"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.ok"},` +
		`"operator_type":"equals","operator_data":{"value":true}}]`
	silent := func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
	closed := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": keep-alive\n\n"))
	}
	cases := map[string]struct {
		target     http.HandlerFunc
		data       string
		assertions string
		message    string
	}{
		"silent until timeout_ms": {
			target: silent, assertions: assertions,
			message: "no event arrived within 200ms, so the assertions checked nothing " +
				"(set allow_no_events to accept an empty stream)",
		},
		"closed by the target": {
			target: closed, assertions: assertions,
			message: "the stream ended before any event arrived, so the assertions checked nothing " +
				"(set allow_no_events to accept an empty stream)",
		},
		"no assertion to check": {target: silent},
		"assertions that never fail the step": {
			target: closed, assertions: assertions, data: `,"stop_on_assertion_failure":false`,
		},
		"silence allowed until timeout_ms": {
			target: silent, assertions: assertions, data: `,"allow_no_events":true`,
		},
		"empty stream allowed": {
			target: closed, assertions: assertions, data: `,"allow_no_events":true`,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(tc.target)
			t.Cleanup(server.Close)
			flowDef := parseFlow(t, `{"version":"1.0","name":"t","edges":[],"nodes":[
				{"id":"stream","type":"sse","data":{"url":"`+server.URL+`","timeout_ms":200`+tc.data+`}`+
				tc.assertions+`}]}`)

			result, err := runner.Run(flowDef, map[string]any{})

			stream := spi.MustAs[*node.SseExecutionResult](result.ExecutionResults["stream"])
			assert.Zero(t, stream.EventCount)
			if tc.message == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.NotNil(t, stream.ErrorCode)
			assert.Equal(t, "SSE_FAILED", *stream.ErrorCode)
			require.NotNil(t, stream.ErrorMsg)
			assert.Equal(t, tc.message, *stream.ErrorMsg)
		})
	}
}

// allow_no_events accepts silence only: an event that does arrive is still
// checked, and a step after a quiet stream reads its outputs.
func TestSseStepThatAllowsNoEventsStillChecksTheOnesItGets(t *testing.T) {
	flow := func(url string) string {
		return `{"version":"1.0","name":"t","edges":[{"id":"e","source":"stream","target":"after","type":"success"}],"nodes":[
			{"id":"stream","type":"sse","data":{"url":"` + url + `","timeout_ms":2000,"allow_no_events":true},
			 "assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.type"},
			 "operator_type":"not_equals","operator_data":{"value":"error"}}]},
			{"id":"after","type":"set_variable","data":{"variables":{"seen":"{{stream.count}}"}}}]}`
	}
	serve := func(t *testing.T, body string) string {
		t.Helper()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte(body))
		}))
		t.Cleanup(server.Close)
		return server.URL
	}

	quiet, err := runner.Run(parseFlow(t, flow(serve(t, ": keep-alive\n\n"))), map[string]any{})
	require.NoError(t, err)
	after := spi.MustAs[*node.SetVariableExecutionResult](quiet.ExecutionResults["after"])
	assert.EqualValues(t, "0", after.Outputs["seen"])

	loud, err := runner.Run(parseFlow(t, flow(serve(t, "data: {\"type\":\"error\"}\n\n"))), map[string]any{})
	require.Error(t, err)
	stream := spi.MustAs[*node.SseExecutionResult](loud.ExecutionResults["stream"])
	assert.Equal(t, 1, stream.EventCount)
}
