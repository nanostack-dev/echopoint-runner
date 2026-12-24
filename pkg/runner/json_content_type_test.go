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
			if isJSON {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
			if contentType != "application/json" && contentType != "application/json; charset=utf-8" {
				assert.IsType(t, "", call.ResponseBodyParsed, "the reported body stays text")
			}
		})
	}
}

// Saved flows were written while a problem body was text, so whatever read that
// text keeps its verdict.
func TestReadersOfTheWholeProblemBodyStillGetItsText(t *testing.T) {
	const body = `{"title": "Taken", "id": 12345678901234567890}`
	const whole = `"extractor_type":"json_path","extractor_data":{"path":"$"}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/problem+json")
		if r.URL.Path == "/empty" {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	const onBody = `"extractor_type":"body","extractor_data":{}`
	const title = `,"operator_data":{"value":"\"title\""}`
	cases := map[string]struct {
		path, assertion string
		passes          bool
	}{
		"contains on the body":        {"/", onBody + `,"operator_type":"contains"` + title, true},
		"contains on json_path $":     {"/", whole + `,"operator_type":"contains"` + title, true},
		"not_contains on json_path $": {"/", whole + `,"operator_type":"not_contains"` + title, false},
		"not_empty on an empty list": {
			"/empty", onBody + `,"operator_type":"not_empty","operator_data":{}`, true,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			flowDef := parseFlow(t, `{"version":"1.0","name":"t","edges":[],"nodes":[
				{"id":"call","type":"request","data":{"method":"GET","url":"`+server.URL+tc.path+`"},
				 "outputs":[{"name":"raw","extractor":{"type":"body"}}],
				 "assertions":[{`+tc.assertion+`}]}]}`)

			result, err := runner.Run(flowDef, map[string]any{})

			assert.Equal(t, tc.passes, err == nil, "%v", err)
			if tc.path == "/" {
				raw, isText := result.ExecutionResults["call"].GetOutputs()["raw"].(string)
				require.True(t, isText)
				assert.Len(t, raw, len(body), "the text is not encoded again")
			}
		})
	}
}
