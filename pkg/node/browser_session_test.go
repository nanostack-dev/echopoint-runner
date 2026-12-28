package node_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	sessionCookie = "cookie-0123456789abcdef"
	sessionToken  = "token-0123456789abcdef"
)

// club shows a name only to a browser that signed in: the server reads a cookie that no
// script can read, and the page reads its local storage.
func club(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/sign-in", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: sessionCookie, Path: "/", HttpOnly: true})
		_, _ = w.Write([]byte(`<title>In</title><h1>Welcome</h1><script>
			localStorage.setItem("token", "` + sessionToken + `"); localStorage.setItem("theme", "dark")</script>`))
	})
	mux.HandleFunc("/home", func(w http.ResponseWriter, r *http.Request) {
		who := "stranger"
		if cookie, err := r.Cookie("sid"); err == nil && cookie.Value == sessionCookie {
			who = "Ada"
		}
		_, _ = w.Write([]byte(`<title>Home</title><h1>Hello ` + who + `</h1><p id="store"></p><p id="shown"></p>
			<script>store.textContent = localStorage.getItem("theme") ?? "none"
			shown.textContent = "key " + localStorage.getItem("token")</script>`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func keepSession(t *testing.T, host *node.BrowserHost, address string) string {
	t.Helper()
	result, err := runBrowserNode(
		t.Context(),
		t,
		host,
		`{"steps":[{"goto":"`+address+`/sign-in"},{"expect":{"role":"heading"},"text":"Welcome"}],"keep_session":true}`,
		nil,
	)
	require.NoError(t, err)
	session, ok := result.Outputs["session"].(string)
	require.True(t, ok, "session is %T", result.Outputs["session"])
	return session
}

func TestBrowserNode_ASessionSignsInAnotherBrowser(t *testing.T) {
	host, server := browserHost(t), club(t)
	session := keepSession(t, host, server.URL)
	home := `"steps":[{"goto":"` + server.URL + `/home"},{"expect":{"role":"heading"},"text":"Hello `

	for range 2 { // one session serves several browsers
		_, err := runBrowserNode(t.Context(), t, host,
			`{`+home+`Ada"},{"expect":{"css":"#store"},"text":"dark"}],"session":"{{sign-in.session}}"}`,
			map[string]any{"sign-in.session": session})
		require.NoError(t, err)
	}
	result, err := runBrowserNode(t.Context(), t, host,
		`{`+home+`stranger"},{"expect":{"css":"#store"},"text":"none"}]}`, nil)
	require.NoError(t, err, "a browser without the session")
	assert.NotContains(t, result.Outputs, "session")
}

func TestBrowserNode_KeepsNoSessionOfAFailure(t *testing.T) {
	host, server := browserHost(t), club(t)
	result, err := runBrowserNode(
		t.Context(),
		t,
		host,
		`{"steps":[{"goto":"`+server.URL+`/sign-in"},{"expect":{"role":"heading"},"text":"Bye","timeout_ms":100}],"keep_session":true}`,
		nil,
	)
	require.Error(t, err)
	assert.NotContains(t, result.Outputs, "session")
}

func TestBrowserNode_ASessionIsASecret(t *testing.T) {
	host, server := browserHost(t), club(t)
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	keep, err := runBrowserNode(
		ctx,
		t,
		host,
		`{"steps":[{"goto":"`+server.URL+`/sign-in"},{"expect":{"role":"heading"},"text":"Welcome"}],"keep_session":true}`,
		nil,
	)
	require.NoError(t, err)
	session := keep.Outputs["session"]
	// The page shows the token, and a step saves the text that has it.
	use, err := runBrowserNode(ctx, t, host, `{"steps":[{"goto":"`+server.URL+`/home"},
		{"read":{"css":"#shown"},"save_as":"shown"},{"read":{"css":"#store"},"save_as":"theme"}],"session":"{{a.session}}"}`,
		map[string]any{"a.session": session})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"shown": "key " + sessionToken, "theme": "dark"}, use.Outputs["values"])

	for name, result := range map[string]spi.AnyResult{"keeps": keep, "uses": use} {
		report, marshalErr := json.Marshal(redactor.Result(result))
		require.NoError(t, marshalErr)
		assert.NotContains(t, string(report), sessionCookie, name)
		assert.NotContains(t, string(report), sessionToken, name)
	}
	report, err := json.Marshal(redactor.Result(use))
	require.NoError(t, err)
	assert.Contains(t, string(report), `"theme":"dark"`, "a short setting is no secret")
	assert.Contains(t, string(report), `"shown":"key ***"`)
}

func TestBrowserNode_RefusesAWrongSession(t *testing.T) {
	const steps = `"steps":[{"goto":"https://example.com"}]`
	for _, literal := range []string{`{\"cookies\":[]}`, "x {{a.session}}", "{{a.session}}{{b.session}}"} {
		_, err := decodeBrowser(t, `{`+steps+`,"session":"`+literal+`"}`)
		require.ErrorContains(t, err, "session must be one reference")
		assert.NotContains(t, err.Error(), "cookies", "the message repeats the value")
	}
	for name, value := range map[string]string{
		"text": "sk-not-a-session", "null": "null", "list": "[]", "empty": "",
		"large": `{"cookies":[],"origins":[],"x":"` + strings.Repeat("x", 1<<20) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runBrowserNode(t.Context(), t, &node.BrowserHost{}, `{`+steps+`,"session":"{{a.session}}"}`,
				map[string]any{"a.session": value})
			require.ErrorContains(t, err, "is not the session of a browser step")
			assert.Equal(t, "BROWSER_INPUT_INVALID", spi.ErrorCode(err))
			assert.NotContains(t, err.Error(), "sk-not")
		})
	}
	_, err := runBrowserNode(t.Context(), t, &node.BrowserHost{}, `{`+steps+`,"session":"{{a.session}}"}`, nil)
	require.ErrorContains(t, err, "missing required input: a.session")
}

func TestBrowserNode_LimitsTheSession(t *testing.T) {
	host := browserHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<h1>Full</h1><script>localStorage.setItem("much", "x".repeat(1 << 20))</script>`))
	}))
	defer server.Close()
	result, err := runBrowserNode(t.Context(), t, host,
		`{"steps":[{"goto":"`+server.URL+`"},{"expect":{"role":"heading"},"text":"Full"}],"keep_session":true}`, nil)
	require.ErrorContains(t, err, "keep_session: the cookies and the local storage have")
	assert.Equal(t, "BROWSER_VALUES_TOO_LARGE", spi.ErrorCode(err))
	assert.NotContains(t, result.Outputs, "session")
}

func TestBrowserNode_SessionIsAnOutputOnlyWhenKept(t *testing.T) {
	const steps = `"steps":[{"goto":"https://example.com"}]`
	keeps, err := decodeBrowser(t, `{`+steps+`,"keep_session":true}`)
	require.NoError(t, err)
	assert.Contains(t, keeps.OutputSchema(), "session")
	uses, err := decodeBrowser(t, `{`+steps+`,"session":"{{a.session}}"}`)
	require.NoError(t, err)
	assert.NotContains(t, uses.OutputSchema(), "session")
	assert.Equal(t, []string{"a.session"}, uses.InputSchema())
}
