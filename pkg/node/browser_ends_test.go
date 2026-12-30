//go:build unix

package node_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// chromiumScript is an executable that starts Chromium after the lines of prelude. The host starts
// it in place of Chromium itself, so that a test can find the process.
func chromiumScript(t *testing.T, prelude string) string {
	t.Helper()
	browserHost(t) // skips without a browser
	chromium, err := saltimbanque.ExecutablePath()
	require.NoError(t, err)
	script := filepath.Join(t.TempDir(), "chromium")
	text := fmt.Sprintf("#!/bin/sh\n%s\nexec '%s' \"$@\"\n", prelude, chromium)
	require.NoError(t, os.WriteFile(script, []byte(text), 0o700))
	return script
}

// watchedHost is a host whose Chromium process a test can find: the number of its process, which
// is also that of its group, is in the file.
func watchedHost(t *testing.T) (*node.BrowserHost, string) {
	t.Helper()
	pidFile := filepath.Join(t.TempDir(), "pid")
	host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		Executable: chromiumScript(t, fmt.Sprintf("echo $$ > '%s'", pidFile)),
		Network:    node.BrowserNetworkPrivate, SkipStartCheck: true,
	})
	require.NoError(t, err)
	return host, pidFile
}

func chromiumGroup(t *testing.T, pidFile string) int {
	t.Helper()
	var group int
	require.Eventually(t, func() bool {
		text, err := os.ReadFile(pidFile)
		if err != nil {
			return false
		}
		group, err = strconv.Atoi(strings.TrimSpace(string(text)))
		return err == nil && group > 1
	}, 20*time.Second, 5*time.Millisecond, "Chromium did not start")
	return group
}

// A page that works against its own end does not keep the browser: the node ends soon after
// timeout_ms, and no process of Chromium is left.
func TestBrowserNode_AlwaysEnds(t *testing.T) {
	t.Parallel()
	// Close to what the limits of saltimbanque allow together. The browsers of this test share the
	// machine.
	const timeout, slack = 2 * time.Second, 45 * time.Second
	for name, tt := range map[string]struct {
		page  string // what / answers; empty never answers
		steps string // after the goto
	}{
		"a server that never answers": {"", ``},
		"an answer without an end": {`<p>start<script src="/endless"></script>`,
			`,{"click":{"role":"button","name":"Never"}}`},
		"a script in an endless loop": {`<button onclick="while (true) {}">Go</button>`,
			`,{"click":{"role":"button","name":"Go"}},{"click":{"role":"button","name":"Go"}}`},
		"an endless loop while the page loads": {`<script>while (true) {}</script>`, ``},
		"an optional click while the page computes": {`<script>setTimeout(() => { while (true) {} }, 300)</script>`,
			`,{"click":{"css":"#a"},"optional":true,"timeout_ms":1000},{"click":{"css":"#b"},"optional":true,"timeout_ms":1000}`},
		"endless windows": {`<button onclick="setInterval(() => open('/'), 1)">Go</button>
			<script>setInterval(() => open(location.href), 1)</script>`,
			`,{"click":{"role":"button","name":"Never"}}`},
		"endless alerts": {`<button onclick="while (true) alert(1)">Go</button>`,
			`,{"click":{"role":"button","name":"Go"}},{"click":{"role":"button","name":"Never"}}`},
		"a page that asks to stay": {`<button onclick="onbeforeunload = e => { e.preventDefault(); while (true) alert(1) }">Go</button>`,
			`,{"click":{"role":"button","name":"Go"}},{"goto":"/"},{"click":{"role":"button","name":"Never"}}`},
		"endless downloads": {`<a href="/file" download>File</a><script>setInterval(() => document.querySelector("a").click(), 5)</script>`,
			`,{"click":{"role":"button","name":"Never"}}`},
		"a download without an end": {`<a href="/endless-file" download>File</a>`,
			`,{"click":{"role":"link","name":"File"},"downloads":"file"}`},
		"a page that loads itself again": {`<script>location.reload()</script>`,
			`,{"click":{"role":"button","name":"Never"}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host, pidFile := watchedHost(t)
			server := httptest.NewServer(hostileSite(tt.page))
			defer server.Close()
			defer server.CloseClientConnections()
			started := time.Now()
			_, err := runBrowserNode(t.Context(), t, host, fmt.Sprintf(
				`{"base_url":%q,"timeout_ms":%d,"keep_session":true,"steps":[{"goto":"/"}%s]}`,
				server.URL, timeout.Milliseconds(), tt.steps), nil)
			took := time.Since(started)
			require.Error(t, err)
			t.Logf("%s after %v: %v", spi.ErrorCode(err), took, err)
			assert.Equal(t, "BROWSER_TIMEOUT", spi.ErrorCode(err))
			assert.Less(t, took, timeout+slack)
			assertGone(t, chromiumGroup(t, pidFile))
		})
	}
}

func assertGone(t *testing.T, group int) {
	t.Helper()
	assert.Eventually(t, func() bool { return syscall.Kill(-group, 0) == syscall.ESRCH }, 2*time.Second,
		20*time.Millisecond, "a process of Chromium is left")
}

func hostileSite(page string) http.Handler {
	mux := http.NewServeMux()
	endless := func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			_, _ = w.Write([]byte("/*" + strings.Repeat(" more", 1000) + "*/"))
			_ = http.NewResponseController(w).Flush()
			time.Sleep(20 * time.Millisecond)
		}
	}
	mux.HandleFunc("/endless", endless)
	mux.HandleFunc("/endless-file", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="file.bin"`)
		endless(w, r)
	})
	mux.HandleFunc("/file", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Disposition", `attachment; filename="file.bin"`)
		_, _ = w.Write(make([]byte, 1<<20))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if page == "" {
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(page))
	})
	return mux
}

// The limits of saltimbanque add up after the timeout. When they are not enough, the browser is
// closed under the steps, whatever they wait for.
func TestBrowserNode_ClosesABrowserThatStaysBusy(t *testing.T) {
	host, pidFile := watchedHost(t)
	node.SetBrowserLimitsForTest(host, 30*time.Second, 0)
	server := httptest.NewServer(hostileSite(`<button onclick="while (true) {}">Go</button>`))
	defer server.Close()
	started := time.Now()
	_, err := runBrowserNode(t.Context(), t, host, fmt.Sprintf(`{"base_url":%q,"timeout_ms":2000,"keep_session":true,
		"steps":[{"goto":"/"},{"click":{"role":"button","name":"Go"}}]}`, server.URL), nil)
	require.Error(t, err)
	// Without it, the picture of the failure, the title and the session take 15 seconds.
	assert.Less(t, time.Since(started), 11*time.Second)
	assertGone(t, chromiumGroup(t, pidFile))
}

// The end of the run leaves nothing to do but to kill the browser.
func TestBrowserNode_EndsSoonAfterTheRun(t *testing.T) {
	host, pidFile := watchedHost(t)
	server := httptest.NewServer(hostileSite(`<button onclick="while (true) {}">Go</button>`))
	defer server.Close()
	const limit = 3 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	started := time.Now()
	_, err := runBrowserNode(ctx, t, host, fmt.Sprintf(`{"base_url":%q,"timeout_ms":600000,"keep_session":true,
		"steps":[{"goto":"/"},{"click":{"role":"button","name":"Go"},"timeout_ms":600000}]}`, server.URL), nil)
	require.Error(t, err)
	t.Logf("%s after %v: %v", spi.ErrorCode(err), time.Since(started), err)
	assert.Less(t, time.Since(started), limit+12*time.Second)
	assertGone(t, chromiumGroup(t, pidFile))
}

// Chromium that does not react any more gets no say in its end.
func TestBrowserNode_KillsAChromiumThatStops(t *testing.T) {
	t.Parallel()
	for _, video := range []bool{false, true} {
		t.Run(fmt.Sprintf("video %v", video), func(t *testing.T) {
			t.Parallel()
			host, pidFile := watchedHost(t)
			var stop sync.Once
			site := hostileSite(`<p>here<script>setTimeout(() => fetch("/stop"), 500)</script>`)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/stop" {
					stop.Do(func() { _ = syscall.Kill(-chromiumGroup(t, pidFile), syscall.SIGSTOP) })
					return
				}
				site.ServeHTTP(w, r)
			}))
			defer server.Close()
			started := time.Now()
			_, err := runBrowserNode(node.WithBrowserVideos(t.Context(), &videoShelf{}), t, host, fmt.Sprintf(
				`{"base_url":%q,"timeout_ms":3000,"video":%v,"steps":[{"goto":"/"},{"click":{"css":"#never"}}]}`,
				server.URL, video), nil)
			require.Error(t, err)
			t.Logf("%s after %v: %v", spi.ErrorCode(err), time.Since(started), err)
			assert.Less(t, time.Since(started), time.Minute)
			assertGone(t, chromiumGroup(t, pidFile))
		})
	}
}

// deafChromium answers only the messages of the start. It ignores every other one, the end of its
// connection and SIGTERM.
const deafChromium = `#!/bin/bash
trap '' TERM
echo $$ > '%s'
while IFS= read -r -d '' message <&3; do
	id=${message#*\"id\":}
	id=${id%%%%[,\}]*}
	case "$message" in
	*Browser.getVersion*) printf '{"id":%%s,"result":{"product":"HeadlessChrome/%s","userAgent":"x"}}\0' "$id" >&4 ;;
	*Target.setAutoAttach*) printf '{"id":%%s,"result":{}}\0' "$id" >&4 ;;
	esac
done
while :; do sleep 1; done
`

func TestBrowserNode_KillsAChromiumThatIgnoresEverything(t *testing.T) {
	t.Parallel()
	for name, version := range map[string]string{"from its start": "", "once it has started": "1.2.3.4"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			pidFile, executable := filepath.Join(directory, "pid"), filepath.Join(directory, "chromium")
			script := fmt.Sprintf(deafChromium, pidFile, version)
			if version == "" {
				script = strings.ReplaceAll(script, "Browser.getVersion", "nothing")
			}
			require.NoError(t, os.WriteFile(executable, []byte(script), 0o700))
			host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
				Executable: executable, Network: node.BrowserNetworkPrivate, SkipStartCheck: true,
			})
			require.NoError(t, err)
			node.SetBrowserLimitsForTest(host, 2*time.Second, time.Second)
			// As in a run with a limit of its own.
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			started := time.Now()
			_, err = runBrowserNode(ctx, t, host, `{"steps":[{"goto":"https://example.com"}]}`, nil)
			assert.Equal(t, "BROWSER_START_FAILED", spi.ErrorCode(err), "%v", err)
			assert.Less(t, time.Since(started), 25*time.Second)
			assert.Equal(t, version, host.Version())
			assertGone(t, chromiumGroup(t, pidFile))
		})
	}
}

// Without the switches that keep Chromium behind the proxy, the page of
// TestBrowserNode_NothingInAPageReachesAPrivateAddress does send UDP. So that test would notice.
func TestBrowserNode_ThePageWouldSendUDP(t *testing.T) {
	in := newInside(t)
	server := httptest.NewServer(probeSite(in))
	defer server.Close()
	host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		Network: node.BrowserNetworkPublic, SkipStartCheck: true,
		Executable: chromiumScript(t, `for a in "$@"; do
			shift
			case "$a" in --webrtc-*|--force-webrtc-*|--host-resolver-rules*|--disable-quic) ;; *) set -- "$@" "$a" ;; esac
		done`),
	})
	require.NoError(t, err)
	node.RedirectBrowserForTest(host, map[string]string{"shop.localhost:80": server.Listener.Addr().String()})
	_, err = runBrowserNode(t.Context(), t, host, probeSteps, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"udp"}, in.seen())
}
