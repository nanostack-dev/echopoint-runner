package runner_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/dynamicvars"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// The password of http_credentials is a secret of the run even when the flow does not say
// so, whatever its length: in the inputs, in every text, in the header that holds it, and in
// the pictures.
func TestRun_BrowserHidesThePasswordOfTheLogin(t *testing.T) {
	// The driver marks what this step saves as a secret when it holds a long one, and the run
	// learns it from there. The other cases show that the run knows the header without it.
	const read = `{"read":{"css":"#header"},"save_as":"header"},`
	for name, tt := range map[string]struct {
		username, password, read string
		options                  []runner.Option
	}{
		"not declared":           {"ada", "hunter2-not-declared", "", nil},
		"not declared, and read": {"ada", "hunter2-not-declared", read, nil},
		"short, not declared":    {"ada", "q7Zk", read, nil},
		"declared": {"ada", "hunter2-declared", "",
			[]runner.Option{runner.WithSecretInputKeys([]string{"SITE_PASSWORD"})}},
		"a username that is new each time": {"{{$uuid}}", "hunter2-not-declared", "",
			[]runner.Option{runner.WithDynamicVars(dynamicvars.New("run"))}},
	} {
		t.Run(name, func(t *testing.T) {
			var sent atomic.Value
			// The site shows the login back in every place that the runner reports.
			site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, password, ok := r.BasicAuth()
				if !ok {
					w.Header().Set("WWW-Authenticate", `Basic realm="staging"`)
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				header := r.Header.Get("Authorization")
				sent.Store(strings.TrimPrefix(header, "Basic "))
				_, _ = fmt.Fprintf(w, `<title>%s %s</title><style>p{font:bold 40px sans-serif}</style>
					<p style="color:#00f">Welcome</p><p id="header" style="color:#080">%s</p><p style="color:#080">%s</p>
					<script>history.replaceState(0, "", "#%[2]s"); setTimeout(() => alert("%[2]s"))</script>`,
					header, password, header, password)
			}))
			defer site.Close()

			observer := &recordingObserver{}
			logs := captureLogs(t)
			definition := `{"name":"ui","initialInputs":{"SITE_PASSWORD":"set at launch"},"nodes":[
				{"id":"ui","type":"browser","data":{"base_url":"` + site.URL + `",
					"http_credentials":{"username":"` + tt.username + `","password":"{{SITE_PASSWORD}}"},"steps":[
					{"goto":"/"},{"expect":{"text":"Welcome"}},{"screenshot":"page"},` + tt.read + `
					{"expect":"page","aria":"- paragraph: Goodbye","timeout_ms":300}]},
				"assertions":[],"outputs":[]}],"edges":[]}`
			result, err := runner.Run(browserFlow(t, definition), map[string]any{"SITE_PASSWORD": tt.password},
				append(tt.options, runner.WithObserver(observer), runner.WithBrowsers(browserHost(t)))...)
			require.Error(t, err)
			reported := []string{logs.String(), err.Error()}
			for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
				encoded, marshalErr := json.Marshal(value)
				require.NoError(t, marshalErr)
				reported = append(reported, string(encoded))
			}
			assertHidden(t, strings.Join(reported, "\n"), tt.password)
			login, _ := sent.Load().(string)
			require.NotEmpty(t, login)
			assertHidden(t, strings.Join(reported, "\n"), login)

			fields := reportedFields(t, result.ExecutionResults["ui"])
			assert.Equal(t, "BROWSER_EXPECTATION_FAILED", fields["error_code"], "the login was right: %v", err)
			assert.Equal(t, map[string]any{"SITE_PASSWORD": redact.Mask}, fields["inputs"])
			blue, green := colors(t, fields)
			require.Len(t, green, 2)
			for i := range green {
				assert.Positive(t, blue[i], "picture %d", i)
				assert.Zero(t, green[i], "picture %d", i)
			}
		})
	}
}

// A node that fails before a browser starts reports its inputs too.
func TestRun_BrowserHidesThePasswordWhenNoBrowserStarts(t *testing.T) {
	const password = "hunter2-not-declared"
	long := `"mocks":[{"url":"**/a","body":"` + strings.Repeat("x", 300<<10) + `"}],`
	for name, tt := range map[string]struct {
		settings, code string
		options        []runner.Option
	}{
		"the runner has none": {"", "BROWSER_NOT_ENABLED", nil},
		"a mock is too large": {long, "BROWSER_INPUT_INVALID", []runner.Option{runner.WithBrowsers(&node.BrowserHost{})}},
	} {
		t.Run(name, func(t *testing.T) {
			observer := &recordingObserver{}
			definition := `{"name":"ui","initialInputs":{"SITE_PASSWORD":"set at launch"},"nodes":[
				{"id":"ui","type":"browser","data":{"base_url":"https://shop.example",` + tt.settings + `
					"http_credentials":{"username":"ada","password":"{{SITE_PASSWORD}}"},"steps":[{"goto":"/"}]},
				"assertions":[],"outputs":[]}],"edges":[]}`
			result, err := runner.Run(browserFlow(t, definition), map[string]any{"SITE_PASSWORD": password},
				append(tt.options, runner.WithObserver(observer))...)
			assert.Equal(t, tt.code, spi.ErrorCode(err))
			for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
				encoded, marshalErr := json.Marshal(value)
				require.NoError(t, marshalErr)
				assertHidden(t, string(encoded), password)
			}
		})
	}
}

// A secret in the answer of a mock is one everywhere: in the picture of the page that shows
// it, and in the warning that quotes a request.
func TestRun_BrowserHidesTheSecretsOfMocks(t *testing.T) {
	page := `<style>p{font:bold 40px sans-serif}</style><p style="color:#00f">Key</p><p id="key" style="color:#080"></p>
		<script>fetch("/api/key").then(r => r.json()).then(k => {
			key.textContent = k.key;
			document.head.append(Object.assign(document.createElement("script"), { src: "/api/key?of=" + k.key }));
			document.title = "ready";
		})</script>`
	ui := `{"id":"ui","type":"browser","data":{"base_url":"SERVER",
		"mocks":[{"url":"**/api/key**","json":{"key":"{{mint.token}}"},"headers":{"X-Key":"{{mint.token}}"}}],
		"steps":[{"goto":"/"},{"expect":"page","title":"ready"},{"expect":{"css":"#key"},"contains":"tok"},
			{"screenshot":"page"},{"expect":{"css":"#key"},"text":"nothing","timeout_ms":300}]},"assertions":[],"outputs":[]}`
	fields, reported, err := runBrowserFlow(t, page, mintNode+","+ui, `{"id":"e","source":"mint","target":"ui"}`)
	require.Error(t, err)
	assertHidden(t, reported, pageToken)
	assert.Contains(t, reported, "so it does not answer this script", "the warning is there")
	blue, green := colors(t, fields)
	require.Len(t, green, 2)
	for i := range green {
		assert.Positive(t, blue[i], "picture %d", i)
		assert.Zero(t, green[i], "picture %d", i)
	}
}
