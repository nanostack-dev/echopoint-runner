package node_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func decodeBrowser(t *testing.T, data string) (node.AnyNode, error) {
	t.Helper()
	return node.UnmarshalNode([]byte(`{"id":"ui","type":"browser","data":` + data + `}`))
}

// testBrowsers is one host for the package: its check starts a browser.
var testBrowsers = sync.OnceValues(func() (*node.BrowserHost, error) {
	return node.NewBrowserHost(context.Background(), node.BrowserOptions{
		MaxConcurrent: 2, Network: node.BrowserNetworkPrivate,
	})
})

// browserHost skips the test on a machine without Chromium, except in CI.
func browserHost(t *testing.T) *node.BrowserHost {
	t.Helper()
	host, err := testBrowsers()
	if err != nil && os.Getenv("CI") == "" {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	return host
}

func runBrowserNode(
	ctx context.Context, t *testing.T, host *node.BrowserHost, data string, inputs map[string]any,
) (*node.BrowserExecutionResult, error) {
	t.Helper()
	n, err := decodeBrowser(t, data)
	require.NoError(t, err)
	if inputs == nil {
		inputs = map[string]any{}
	}
	result, execErr := n.Execute(spi.ExecutionContext{Ctx: node.WithBrowsers(ctx, host), Inputs: inputs})
	typed, ok := result.(*node.BrowserExecutionResult)
	require.True(t, ok, "result is %T", result)
	return typed, execErr
}

func shop(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/login", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Sign in</title><form action="/account">
			<label>Email <input name="email"></label>
			<label>Invoice <input type="file" id="file"></label><output id="got"></output>
			<button>Sign in</button></form>
			<script>file.onchange = async () => { got.textContent = file.files[0].name + ": " + await file.files[0].text() }</script>`))
	})
	mux.HandleFunc("/account", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`<title>Account</title><h1>Hello ` + r.FormValue("email") +
			`</h1><p data-testid="order">A-1042</p>`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// pictureSteps are n steps that take a picture. Each name is given once.
func pictureSteps(n int) string {
	list := make([]string, n)
	for i := range list {
		list[i] = fmt.Sprintf(`{"screenshot":"page-%d"}`, i)
	}
	return strings.Join(list, ",")
}

func TestBrowserNode_Validate(t *testing.T) {
	manySteps := strings.TrimSuffix(strings.Repeat(`{"goto":"/"},`, 201), ",")
	longSteps := strings.TrimSuffix(strings.Repeat(
		`{"fill":{"label":"Note"},"value":"`+strings.Repeat("x", 400<<10)+`"},`, 3), ",")
	for _, tt := range []struct {
		name    string
		data    string
		wantErr string
	}{
		{"valid", `{"base_url":"{{shop}}","viewport":"1280x720","steps":[{"goto":"/"},{"click":{"role":"button"}}]}`, ""},
		{"no steps", `{"steps":[]}`, "at least one step"},
		{"too many steps", `{"base_url":"https://example.com","steps":[` + manySteps + `]}`, "at most 200"},
		{"seven pictures", `{"steps":[` + pictureSteps(7) + `]}`, ""},
		{"too many pictures", `{"steps":[` + pictureSteps(8) + `]}`, "8 screenshot steps, at most 7"},
		{"too much text", `{"steps":[` + longSteps + `]}`, "larger than 1 MiB"},
		{"a step without a verb", `{"steps":[{"name":"nothing"}]}`, "step"},
		{"an unknown field", `{"steps":[{"goto":"https://example.com","selector":"x"}]}`, "selector"},
		{"timeout too long", `{"steps":[{"goto":"https://example.com"}],"timeout_ms":600001}`, "timeout_ms"},
		{"huge viewport", `{"viewport":"5000x720","steps":[{"goto":"https://example.com"}]}`, "viewport"},
		{"a local file", `{"steps":[{"goto":"file:///etc/passwd"}]}`, "http"},
		{"upload of an unknown file",
			`{"steps":[{"upload":{"label":"Invoice"},"files":["invoice"]}]}`, "not in files"},
		{"upload of a path of the host",
			`{"steps":[{"upload":{"label":"Invoice"},"files":["/etc/passwd"]}]}`, "is a path"},
		{"a filename with a path",
			`{"steps":[{"goto":"https://example.com"}],"files":{"a":{"filename":"../a","content":""}}}`, "without a path"},
		{"content that is not base64",
			`{"steps":[{"goto":"https://example.com"}],"files":{"a":{"filename":"a","content":"?","encoding":"base64"}}}`,
			"base64"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeBrowser(t, tt.data)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestBrowserNode_Schemas(t *testing.T) {
	n, err := decodeBrowser(t, `{"base_url":"{{shop}}","steps":[
		{"goto":"/{{create.id}}"},{"fill":{"label":"Email"},"value":"{{$uuid}}@example.com"},
		{"read":{"testid":"order"},"save_as":"order"},{"expect":"page","url":"/{{steps.order}}"}],
		"files":{"a":{"filename":"a.txt","content":"{{note}}"},"b":{"filename":"b","content":"e3t4fX0=","encoding":"base64"}}}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"create.id", "note", "shop"}, n.InputSchema())
	assert.Equal(t, []string{"values", "final_url", "title", "duration_ms"}, n.OutputSchema())
}

func TestBrowserNode_RefusesBeforeABrowserStarts(t *testing.T) {
	const data = `{"steps":[{"goto":"https://example.com/{{id}}"}]}`
	t.Run("not enabled", func(t *testing.T) {
		result, err := runBrowserNode(t.Context(), t, nil, data, map[string]any{"id": "1"})
		assert.Equal(t, "BROWSER_NOT_ENABLED", spi.ErrorCode(err))
		assert.Equal(t, "BROWSER_NOT_ENABLED", *result.ErrorCode)
	})
	t.Run("on a Cloud job, whatever the option says", func(t *testing.T) {
		t.Setenv("CLOUD_JOB_ID", "job")
		_, err := runBrowserNode(t.Context(), t, &node.BrowserHost{}, data, map[string]any{"id": "1"})
		assert.Equal(t, "BROWSER_NEEDS_SELF_HOSTED_RUNNER", spi.ErrorCode(err))
	})
	t.Run("missing input", func(t *testing.T) {
		_, err := runBrowserNode(t.Context(), t, &node.BrowserHost{}, data, nil)
		require.ErrorContains(t, err, "missing required input: id")
	})
}

func TestBrowserNode_RunsSteps(t *testing.T) {
	host, server := browserHost(t), shop(t)
	result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"{{shop}}","steps":[
		{"goto":"/login"},
		{"fill":{"label":"Email"},"value":"{{user.email}}"},
		{"upload":{"label":"Invoice"},"files":["invoice"]},
		{"expect":{"css":"#got"},"text":"invoice.txt: total 42"},
		{"click":{"role":"button","name":"Sign in"}},
		{"expect":{"role":"heading"},"contains":"ada@example.com"},
		{"read":{"testid":"order"},"save_as":"order"},
		{"screenshot":"account"}],
		"files":{"invoice":{"filename":"invoice.txt","content":"total {{total}}"}}}`,
		map[string]any{"shop": server.URL, "user": map[string]any{"email": "ada@example.com"}, "total": 42.0})
	require.NoError(t, err)

	assert.Equal(t, map[string]any{"order": "A-1042"}, result.Outputs["values"])
	assert.Equal(t, "Account", result.Outputs["title"])
	assert.True(t, strings.HasPrefix(result.FinalURL, server.URL+"/account?"), result.FinalURL)
	assert.Positive(t, result.Outputs["duration_ms"])
	assert.Regexp(t, `^\d+(\.\d+)+$`, result.BrowserVersion)
	require.Len(t, result.Steps, 8)
	for _, step := range result.Steps {
		assert.Equal(t, steps.Passed, step.Status, "step %d", step.Index)
	}
	require.Len(t, result.Screenshots, 1)
	assert.Equal(t, "account", result.Screenshots[0].Name)
	assert.NotEmpty(t, result.Screenshots[0].Data)
	require.NotNil(t, result.AssertionContext())
}

func TestBrowserNode_Failures(t *testing.T) {
	host, server := browserHost(t), shop(t)
	for _, tt := range []struct {
		name, steps, code, message string
	}{
		{"an expectation", `{"goto":"/login"},{"expect":"page","title":"Welcome","timeout_ms":300},{"goto":"/account"}`,
			"BROWSER_EXPECTATION_FAILED", "Sign in"},
		{"an action", `{"goto":"/login"},{"click":{"role":"button","name":"Pay"},"timeout_ms":300},{"goto":"/account"}`,
			"BROWSER_STEP_FAILED", "Pay"},
		{"the metadata service", `{"goto":"/login"},{"goto":"http://169.254.169.254/latest/meta-data/"},{"goto":"/account"}`,
			"BROWSER_ADDRESS_REFUSED", "169.254.169.254"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := runBrowserNode(t.Context(), t, host,
				`{"base_url":"`+server.URL+`","steps":[`+tt.steps+`]}`, nil)
			require.ErrorContains(t, err, tt.message)
			assert.Equal(t, tt.code, spi.ErrorCode(err))
			assert.Equal(t, tt.code, *result.ErrorCode)
			require.Len(t, result.Steps, 3)
			assert.Equal(t, steps.Passed, result.Steps[0].Status)
			assert.Equal(t, steps.Failed, result.Steps[1].Status)
			assert.Equal(t, steps.NotRun, result.Steps[2].Status)
			require.NotEmpty(t, result.Screenshots, "a failure has a picture")
			assert.Equal(t, "failure", result.Screenshots[len(result.Screenshots)-1].Name)
			assert.Nil(t, result.AssertionContext())
		})
	}
}

func TestBrowserNode_StopsAtTheTimeoutAndOnCancel(t *testing.T) {
	host, server := browserHost(t), shop(t)
	data := func(timeoutMs string) string {
		return `{"base_url":"` + server.URL + `","timeout_ms":` + timeoutMs + `,"steps":[{"goto":"/login"},
			{"expect":"page","title":"Never","timeout_ms":60000}]}`
	}
	t.Run("timeout", func(t *testing.T) {
		started := time.Now()
		_, err := runBrowserNode(t.Context(), t, host, data("2000"), nil)
		require.Error(t, err)
		assert.Equal(t, "BROWSER_TIMEOUT", spi.ErrorCode(err))
		assert.Less(t, time.Since(started), 20*time.Second)
	})
	t.Run("cancel", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(2*time.Second, cancel)
		started := time.Now()
		_, err := runBrowserNode(ctx, t, host, data("60000"), nil)
		require.Error(t, err)
		assert.Equal(t, "BROWSER_CANCELLED", spi.ErrorCode(err))
		assert.Less(t, time.Since(started), 20*time.Second)
	})
}

func TestBrowserNode_ResultJSON(t *testing.T) {
	host, server := browserHost(t), shop(t)
	result, err := runBrowserNode(t.Context(), t, host,
		`{"base_url":"`+server.URL+`","steps":[{"goto":"/login"}]}`, nil)
	require.NoError(t, err)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encoded, &fields))
	assert.Equal(t, "browser", fields["node_type"])
	assert.Equal(t, "Sign in", fields["title"])
	assert.NotContains(t, fields, "screenshots")
}

// The page writes its title and address, as long as it likes.
func TestBrowserNode_CutsTheTitleAndTheAddress(t *testing.T) {
	host := browserHost(t)
	for name, tt := range map[string]struct{ script, title string }{
		"a long title": {`document.title = "x".repeat(100 << 20); history.replaceState(0, "", "#" + "y".repeat(1 << 20))`,
			strings.Repeat("x", 2048) + "…"},
		"a title that lies about its length": {`history.replaceState(0, "", "#" + "y".repeat(1 << 20));
			String.prototype.slice = String.prototype.substring = () => "x".repeat(1 << 20);
			Object.defineProperty(document, "title", { get: () => ({ length: 1, 0: "x".repeat(1 << 20) }) })`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`<title>x</title><script>` + tt.script + `</script>`))
			}))
			defer server.Close()
			result, err := runBrowserNode(t.Context(), t, host, `{"steps":[{"goto":"`+server.URL+`"}]}`, nil)
			require.NoError(t, err)
			assert.Len(t, result.Title, len(tt.title))
			assert.Equal(t, tt.title, result.Title)
			assert.Equal(t, result.Title, result.Outputs["title"])
			assert.Len(t, result.FinalURL, 2048+len("…"))
			assert.Equal(t, result.FinalURL, result.Outputs["final_url"])
		})
	}
}

// A value that was cut would be a wrong value for the next node, so the node fails.
func TestBrowserNode_LimitsTheSavedValues(t *testing.T) {
	host := browserHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<p>` + strings.Repeat("x", 600<<10) + `</p>`))
	}))
	defer server.Close()
	data := func(reads ...string) string {
		return `{"steps":[{"goto":"` + server.URL + `"},` + strings.Join(reads, ",") + `]}`
	}
	const first, second = `{"read":{"css":"p"},"save_as":"a"}`, `{"read":{"css":"p"},"save_as":"b"}`

	result, err := runBrowserNode(t.Context(), t, host, data(first), nil)
	require.NoError(t, err)
	assert.Len(t, result.Outputs["values"].(map[string]any)["a"], 600<<10)

	result, err = runBrowserNode(t.Context(), t, host, data(first, second), nil)
	assert.Equal(t, "BROWSER_VALUES_TOO_LARGE", spi.ErrorCode(err))
	assert.Equal(t, "BROWSER_VALUES_TOO_LARGE", *result.ErrorCode)
	assert.Empty(t, result.Outputs["values"])
}

// Seven pictures leave a place for the one that shows the failure, whatever their size.
func TestBrowserNode_KeepsThePictureOfTheFailure(t *testing.T) {
	host := browserHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<body style="margin:0"><canvas id="noise" width="1920" height="1080"></canvas><script>
			const canvas = noise.getContext("2d"), pixels = canvas.createImageData(1920, 1080);
			for (let i = 0; i < pixels.data.length; i++) pixels.data[i] = i % 4 == 3 ? 255 : Math.random() * 256;
			canvas.putImageData(pixels, 0, 0)</script>`))
	}))
	defer server.Close()
	result, err := runBrowserNode(t.Context(), t, host, `{"viewport":"1920x1080","steps":[{"goto":"`+server.URL+`"},`+
		pictureSteps(7)+`,{"click":{"role":"button","name":"Pay"},"timeout_ms":300}]}`, nil)
	require.Error(t, err)
	require.Len(t, result.Screenshots, 8)
	assert.Equal(t, "failure", result.Screenshots[7].Name)
	assert.NotEmpty(t, result.Screenshots[7].Data)
}
