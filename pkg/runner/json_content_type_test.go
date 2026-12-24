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

// APIs answer errors as application/problem+json and resources as
// application/vnd.api+json; json_path reads both like plain JSON.
func TestJSONPathReadsEveryJSONContentType(t *testing.T) {
	cases := map[string]bool{
		"application/json":                        true,
		"application/json; charset=utf-8":         true,
		"Application/JSON":                        true,
		"application/problem+json":                true,
		"application/vnd.api+json; charset=utf-8": true,
		"application/HAL+JSON":                    true,
		"text/plain":                              false,
		"text/plain; note=\"application/x+json\"": false,
		"application/xml":                         false,
	}
	for contentType, isJSON := range cases {
		t.Run(contentType, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", contentType)
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"code":"TAKEN"}`))
			}))
			t.Cleanup(server.Close)
			flowDef := parseFlow(t, `{"version":"1.0","name":"t","edges":[],"nodes":[
				{"id":"call","type":"request","data":{"method":"GET","url":"`+server.URL+`"},
				 "assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.code"},
					"operator_type":"equals","operator_data":{"value":"TAKEN"}}]}]}`)

			result, err := runner.Run(flowDef, map[string]any{})

			call := spi.MustAs[*node.RequestExecutionResult](result.ExecutionResults["call"])
			if !isJSON {
				require.Error(t, err)
				assert.IsType(t, "", call.ResponseBodyParsed, "the body stays text")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, map[string]any{"code": "TAKEN"}, call.ResponseBodyParsed)
		})
	}
}

// A text check of the whole body keeps reading the text the target sent.
func TestTextAssertionOnAProblemBodyReadsItsText(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		_, _ = w.Write([]byte(`{"title": "Taken"}`))
	}))
	t.Cleanup(server.Close)
	flowDef := parseFlow(t, `{"version":"1.0","name":"t","edges":[],"nodes":[
		{"id":"call","type":"request","data":{"method":"GET","url":"`+server.URL+`"},
		 "assertions":[{"extractor_type":"body","extractor_data":{},
			"operator_type":"contains","operator_data":{"value":"\"title\": \"Taken\""}}]}]}`)

	_, err := runner.Run(flowDef, map[string]any{})

	require.NoError(t, err)
}
