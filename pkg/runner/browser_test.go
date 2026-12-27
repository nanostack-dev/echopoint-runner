package runner_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	browserSecret = "browser-secret-password-never-reported"
	pageSecret    = "one-time-code-read-from-the-page"
)

func browserFlow(t *testing.T, definition string) flow.Flow {
	t.Helper()
	parsed, err := flow.ParseFromJSON([]byte(definition))
	require.NoError(t, err)
	return *parsed
}

func reportedFields(t *testing.T, result spi.AnyResult) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encoded, &fields))
	return fields
}

// browserHost skips the test on a machine without Chromium, except in CI.
func browserHost(t *testing.T) *node.BrowserHost {
	t.Helper()
	host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		MaxConcurrent: 1, Network: node.BrowserNetworkPrivate,
	})
	if err != nil && os.Getenv("CI") == "" {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	return host
}

func TestRun_BrowserNodeIsOffByDefault(t *testing.T) {
	result, err := runner.Run(browserFlow(t, `{"name":"ui","nodes":[{"id":"ui","type":"browser",
		"data":{"steps":[{"goto":"https://example.com"}]},"assertions":[],"outputs":[]}],"edges":[]}`), nil)
	require.Error(t, err)
	assert.Equal(t, node.BrowserNotEnabledCode, spi.ErrorCode(err))
	assert.False(t, result.Success)
}

// A password that a step types, and a code that a step reads as a secret, stay
// out of everything that the run reports, also when the page shows them and a
// step fails on them. The next node still reads the real code.
func TestRun_BrowserNodeMasksSecrets(t *testing.T) {
	host := browserHost(t)
	var gotCode string
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Sign in</title><label>Password <input id="p"></label>
			<p data-testid="code">` + pageSecret + `</p><p id="echo"></p>
			<script>p.oninput = () => { echo.textContent = p.value; document.title = p.value; history.replaceState(0, "", "#" + p.value) }</script>`))
	})
	mux.HandleFunc("/verify", func(_ http.ResponseWriter, r *http.Request) { gotCode = r.URL.Query().Get("code") })
	server := httptest.NewServer(mux)
	defer server.Close()

	definition := `{"name":"ui","initialInputs":{"PASSWORD":"set at launch"},"nodes":[
		{"id":"ui","type":"browser","data":{"base_url":"` + server.URL + `","steps":[
			{"goto":"/"},
			{"read":{"testid":"code"},"save_as":"code","secret":true},
			{"fill":{"label":"Password"},"value":"{{PASSWORD}}"},
			{"screenshot":"filled"},
			{"expect":{"css":"#echo"},"text":"nothing","timeout_ms":300}]},"assertions":[],"outputs":[]},
		{"id":"verify","type":"request","run_when":"always","data":{"method":"GET",
			"url":"` + server.URL + `/verify?code={{ui.values.code}}"},"assertions":[],"outputs":[]}],
		"edges":[{"id":"e","source":"ui","target":"verify"}]}`
	logs := captureLogs(t)
	observer := &recordingObserver{}
	result, err := runner.Run(browserFlow(t, definition), map[string]any{"PASSWORD": browserSecret},
		runner.WithObserver(observer), runner.WithSecretInputKeys([]string{"PASSWORD"}), runner.WithBrowsers(host))
	require.Error(t, err)
	assert.Equal(t, "BROWSER_EXPECTATION_FAILED", spi.ErrorCode(err))
	assert.Equal(t, pageSecret, gotCode, "the next node reads the real value")

	fields := reportedFields(t, result.ExecutionResults["ui"])
	assert.Equal(t, redact.Mask, fields["title"])
	assert.Equal(t, server.URL+"/#"+redact.Mask, fields["final_url"])
	outputs, ok := fields["outputs"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"code": redact.Mask}, outputs["values"])

	reported := []string{logs.String(), err.Error()}
	for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
		encoded, marshalErr := json.Marshal(value)
		require.NoError(t, marshalErr)
		reported = append(reported, string(encoded))
	}
	for _, part := range reported {
		assert.NotContains(t, part, browserSecret)
		assert.NotContains(t, part, pageSecret)
	}
}
