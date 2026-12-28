package node_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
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
		"text": "sk-not-a-session", "null": "null", "list": "[]", "empty": "", "object": "{}",
		"answer": `{"token":"sk-not-a-session"}`,
		"large":  `{"cookies":[],"origins":[],"x":"` + strings.Repeat("x", 1<<20) + `"}`,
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

// memberPage signs in with every shape that a token has in a browser, and /me shows them all.
func memberPage(t *testing.T, script string) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/sign-in", func(w http.ResponseWriter, _ *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "sid", Value: "sid-1234", Path: "/", HttpOnly: true})
		http.SetCookie(w, &http.Cookie{Name: "lang", Value: "french", Path: "/"})
		http.SetCookie(
			w,
			&http.Cookie{Name: "box", Value: url.QueryEscape(`{"t":"boxed-0123456789abcdef"}`), Path: "/"},
		)
		_, _ = w.Write([]byte(`<h1>Welcome</h1><p>nested-0123456789abcdef</p><script>
			localStorage.setItem("auth", JSON.stringify({user: {access_token: "nested-0123456789abcdef"}, plan: "free"}))
			localStorage.setItem("header", "Bearer bearer-0123456789abcdef")
			localStorage.setItem("returnTo", location.origin + "/me")
			localStorage.setItem("note", "a sentence of short words that no one hides")
			` + script + `</script>`))
	})
	mux.HandleFunc("/me", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Me</title><h1>Me</h1><p id="all">nested-0123456789abcdef bearer-0123456789abcdef
			sid-1234 boxed-0123456789abcdef french free a sentence of short words</p>`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

const signInAndKeep = `{"steps":[{"goto":"%s/sign-in"},{"expect":{"role":"heading"},"text":"Welcome"},{"screenshot":"in"}],"keep_session":true}`

func reportOf(t *testing.T, redactor *redact.Redactor, result spi.AnyResult) string {
	t.Helper()
	report, err := json.Marshal(redactor.Result(result))
	require.NoError(t, err)
	return string(report)
}

func TestBrowserNode_MasksEachTokenOfASession(t *testing.T) {
	host, server := browserHost(t), memberPage(t, "")
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	keep, err := runBrowserNode(ctx, t, host, fmt.Sprintf(signInAndKeep, server.URL), nil)
	require.NoError(t, err)
	require.Len(t, keep.Screenshots, 1)
	assert.Equal(t, "may_show_secret", keep.Screenshots[0].Omitted, "nobody knew the token yet")

	use, err := runBrowserNode(ctx, t, host, `{"steps":[{"goto":"`+server.URL+`/me"},
		{"read":{"css":"#all"},"save_as":"all"},{"screenshot":"me"}],"session":"{{a.session}}"}`,
		map[string]any{"a.session": keep.Outputs["session"]})
	require.NoError(t, err)
	report := reportOf(t, redactor, use)
	for _, token := range []string{"nested-0123", "bearer-0123", "sid-1234", "boxed-0123"} {
		assert.NotContains(t, report, token)
	}
	assert.Contains(t, report, "french free a sentence of short words")
	assert.Contains(t, report, server.URL+"/me", "an address is no token")
	require.Len(t, use.Screenshots, 1)
	assert.Empty(t, use.Screenshots[0].Omitted)
}

// The session of a real app has 10 KB and more, and a page must still be searched in time.
func TestBrowserNode_TakesPicturesWithALargeSession(t *testing.T) {
	host := browserHost(t)
	server := memberPage(t, `
		for (let i = 0; i < 150; i++) localStorage.setItem("k" + i, String(i).padStart(36, "v"))
		localStorage.setItem("blob", "b".repeat(200000))`)
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	keep, err := runBrowserNode(ctx, t, host, fmt.Sprintf(signInAndKeep, server.URL), nil)
	require.NoError(t, err)
	use, err := runBrowserNode(ctx, t, host,
		`{"steps":[{"goto":"`+server.URL+`/me"},{"screenshot":"me"}],"session":"{{a.session}}"}`,
		map[string]any{"a.session": keep.Outputs["session"]})
	require.NoError(t, err)
	require.Len(t, use.Screenshots, 1)
	assert.NotEmpty(t, use.Screenshots[0].Data)
	report := reportOf(t, redactor, use)
	assert.NotContains(t, report, "bbbbbbbb")
	assert.NotContains(t, report, "vvvvvvvv")
}

// The run masks a limited number of values. Past it, the report leaves out what a page showed.
func TestBrowserNode_SealsTheReportOfASessionWithTooManyTokens(t *testing.T) {
	host := browserHost(t)
	server := memberPage(t, `for (let i = 0; i < 600; i++) localStorage.setItem("k" + i, String(i).padStart(36, "v"))`)
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	keep, err := runBrowserNode(ctx, t, host, fmt.Sprintf(signInAndKeep, server.URL), nil)
	require.NoError(t, err)
	use, err := runBrowserNode(ctx, t, host, `{"steps":[{"goto":"`+server.URL+`/me"},
		{"read":{"css":"#all"},"save_as":"all"}],"session":"{{a.session}}"}`,
		map[string]any{"a.session": keep.Outputs["session"]})
	require.NoError(t, err)
	for name, result := range map[string]spi.AnyResult{"keeps": keep, "uses": use} {
		report := reportOf(t, redactor, result)
		assert.NotContains(t, report, "vvvvvvvv", name)
		assert.NotContains(t, report, "0123456789abcdef", name)
		assert.NotContains(t, report, `"steps"`, name)
	}
	assert.NotEmpty(t, use.Outputs["values"], "the next node still reads it")
}

func TestBrowserNode_MasksASessionBeforeABrowserStarts(t *testing.T) {
	for name, session := range map[string]string{
		"a session":     `{"cookies":[{"name":"sid","value":"cookie-0123456789abcdef"}],"origins":[]}`,
		"not a session": `cookie-0123456789abcdef`,
	} {
		t.Run(name, func(t *testing.T) {
			redactor := &redact.Redactor{}
			result, err := runBrowserNode(redact.WithLearner(t.Context(), redactor), t, &node.BrowserHost{},
				`{"steps":[{"goto":"https://example.com/{{missing.id}}"}],"session":"{{a.session}}"}`,
				map[string]any{"a.session": session})
			require.Error(t, err)
			assert.NotContains(t, reportOf(t, redactor, result), "0123456789abcdef")
		})
	}
}

func TestBrowserNode_AFailureShowsNoTokenOfItsSession(t *testing.T) {
	host, server := browserHost(t), memberPage(t, "")
	redactor := &redact.Redactor{}
	result, err := runBrowserNode(
		redact.WithLearner(t.Context(), redactor),
		t,
		host,
		`{"steps":[{"goto":"`+server.URL+`/sign-in"},{"expect":{"css":"p"},"text":"Paid","timeout_ms":100}],"keep_session":true}`,
		nil,
	)
	require.Error(t, err)
	report := reportOf(t, redactor, result)
	assert.Contains(t, report, "Paid", "the reason stays")
	assert.NotContains(t, report, "nested-0123")
	assert.NotContains(t, result.Outputs, "session")
}

func TestBrowserNode_KeepsNoSessionWithTooManyValues(t *testing.T) {
	host := browserHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<p>` + strings.Repeat("a", 600_000) + `</p>`))
	}))
	defer server.Close()
	result, err := runBrowserNode(t.Context(), t, host, `{"steps":[{"goto":"`+server.URL+`"},
		{"read":{"css":"p"},"save_as":"a"},{"read":{"css":"p"},"save_as":"b"}],"keep_session":true}`, nil)
	require.Error(t, err)
	assert.Equal(t, "BROWSER_VALUES_TOO_LARGE", spi.ErrorCode(err))
	assert.NotContains(t, result.Outputs, "session")
}
