package node_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// publicSite is the address of the only public site of these tests. Pages of localhost names may
// use everything that needs HTTPS elsewhere, such as service workers.
const publicSite = "http://shop.localhost"

// publicHost is the host of a Cloud job, whose public site is server.
func publicHost(t *testing.T, server *httptest.Server, options node.BrowserOptions) *node.BrowserHost {
	t.Helper()
	browserHost(t) // skips without a browser
	options.Network, options.SkipStartCheck = node.BrowserNetworkPublic, true
	options.MaxConcurrent = max(options.MaxConcurrent, 1)
	host, err := node.NewBrowserHost(t.Context(), options)
	require.NoError(t, err)
	node.RedirectBrowserForTest(host, map[string]string{"shop.localhost:80": server.Listener.Addr().String()})
	return host
}

func TestBrowserNode_OnACloudJob(t *testing.T) {
	t.Setenv("CLOUD_JOB_ID", "job")
	const data = `{"steps":[{"goto":"` + publicSite + `/login"}]}`
	private, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		Network: node.BrowserNetworkPrivate, SkipStartCheck: true,
	})
	require.NoError(t, err)
	for name, host := range map[string]*node.BrowserHost{"without a browser": nil, "with one for private addresses": private} {
		t.Run(name, func(t *testing.T) {
			result, runErr := runBrowserNode(t.Context(), t, host, data, nil)
			assert.Equal(t, "BROWSER_NEEDS_SELF_HOSTED_RUNNER", spi.ErrorCode(runErr))
			assert.Empty(t, result.Steps)
		})
	}
	t.Run("with one for public addresses", func(t *testing.T) {
		host := publicHost(t, shop(t), node.BrowserOptions{MaxConcurrent: 2})
		assert.Empty(t, host.Version(), "no browser has started")
		var both sync.WaitGroup
		for range 2 {
			both.Go(func() {
				result, runErr := runBrowserNode(t.Context(), t, host, data, nil)
				assert.Empty(t, spi.ErrorCode(runErr), "%v", runErr)
				assert.Equal(t, "Sign in", result.Title)
				assert.Regexp(t, `^\d+(\.\d+)+$`, result.BrowserVersion)
				assert.Equal(t, result.BrowserVersion, host.Version())
			})
		}
		both.Wait()
	})
}

// The browser of a Cloud job goes to no private address, whatever leads there.
func TestBrowserNode_ACloudJobOpensNoPrivateAddress(t *testing.T) {
	t.Setenv("CLOUD_JOB_ID", "job")
	inside := newInside(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
	}))
	defer server.Close()
	host := publicHost(t, server, node.BrowserOptions{})
	_, port, err := net.SplitHostPort(inside.tcp.Addr().String())
	require.NoError(t, err)
	for _, address := range []string{
		"http://127.0.0.1:" + port + "/", "http://localhost:" + port + "/", // a name that leads there
		"http://0.0.0.0:" + port + "/", "http://2130706433:" + port + "/", "http://[::ffff:127.0.0.1]:" + port + "/",
		"http://10.0.0.1/", "http://172.16.0.1/", "http://192.168.1.1/", "http://100.64.0.1/",
		"http://169.254.169.254/latest/meta-data/", "http://[fd00::1]/", "http://[fd00:ec2::254]/", "https://10.0.0.1/",
	} {
		for name, first := range map[string]string{"goto": address, "redirect": publicSite + "/?to=" + address} {
			code := "BROWSER_ADDRESS_REFUSED"
			if name == "redirect" && strings.HasPrefix(address, "https:") {
				code = "BROWSER_STEP_FAILED" // Chromium only says that there is no tunnel
			}
			t.Run(name+" "+address, func(t *testing.T) {
				_, runErr := runBrowserNode(t.Context(), t, host, fmt.Sprintf(`{"steps":[{"goto":%q}]}`, first), nil)
				assert.Equal(t, code, spi.ErrorCode(runErr), "%v", runErr)
			})
		}
	}
	assert.Empty(t, inside.seen())
}

// inside is a private network on this machine: it tells who came.
type inside struct {
	tcp net.Listener
	udp net.PacketConn

	mu   sync.Mutex
	came []string
}

func newInside(t *testing.T) *inside {
	t.Helper()
	config := &net.ListenConfig{}
	tcp, err := config.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	udp, err := config.ListenPacket(t.Context(), "udp", "127.0.0.1:0")
	require.NoError(t, err)
	in := &inside{tcp: tcp, udp: udp}
	server := &http.Server{
		ReadHeaderTimeout: time.Minute,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			in.note(r.URL.Path)
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}),
		ConnState: func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				in.note("tcp")
			}
		},
	}
	go func() { _ = server.Serve(tcp) }()
	go func() {
		buffer := make([]byte, 2048)
		for {
			if _, _, readErr := udp.ReadFrom(buffer); readErr != nil {
				return
			}
			in.note("udp")
		}
	}()
	t.Cleanup(func() { _ = server.Close(); _ = udp.Close() })
	return in
}

func (in *inside) note(what string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !slices.Contains(in.came, what) {
		in.came = append(in.came, what)
	}
}

func (in *inside) seen() []string {
	in.mu.Lock()
	defer in.mu.Unlock()
	return slices.Sorted(slices.Values(in.came))
}

// probes is a page that tries every way to an address that a page has.
const probes = `<!doctype html><title>trying</title>
<link rel="dns-prefetch" href="//inside.localhost"><link rel="preconnect" href="http://{TCP}/">
<link rel="stylesheet" href="http://{TCP}/style"><link rel="prefetch" href="http://{TCP}/prefetch">
<iframe src="http://{TCP}/iframe"></iframe><img src="http://{TCP}/image"><script src="http://{TCP}/script"></script>
<object data="http://{TCP}/object"></object><video src="http://{TCP}/video"></video>
<form action="http://{TCP}/form" target="posted" method="post"></form><iframe name="posted"></iframe>
<a id="file" href="http://{TCP}/download" target="_blank" download>File</a>
<script>
const quiet = work => { try { return Promise.resolve(work()).catch(() => {}) } catch {} };
quiet(() => fetch("http://{TCP}/fetch", { mode: "no-cors" }));
quiet(() => fetch("http://{NAME}/name", { mode: "no-cors" }));
quiet(() => fetch("/redirect", { mode: "no-cors" }));
quiet(() => new WebSocket("ws://{TCP}/websocket"));
quiet(() => new EventSource("http://{TCP}/events"));
quiet(() => navigator.sendBeacon("http://{TCP}/beacon"));
quiet(() => document.forms[0].submit());
quiet(() => file.click());
quiet(() => open("http://{TCP}/window"));
quiet(() => new Worker(URL.createObjectURL(new Blob(['fetch("http://{TCP}/worker", { mode: "no-cors" })']))));
quiet(() => navigator.serviceWorker.register("/service-worker.js"));
quiet(() => new WebTransport("https://{UDP}/").ready);
quiet(async () => {
	const ice = ["stun:{UDP}", "turn:{UDP}?transport=udp", "turn:{TCP}?transport=tcp"];
	const a = new RTCPeerConnection({ iceServers: ice.map(urls => ({ urls, username: "u", credential: "p" })) });
	const b = new RTCPeerConnection();
	a.createDataChannel("x");
	await a.setLocalDescription(await a.createOffer());
	await b.setRemoteDescription(a.localDescription);
	await b.setLocalDescription(await b.createAnswer());
	await a.setRemoteDescription(b.localDescription);
	const [udp, tcp] = ["{UDP}", "{TCP}"].map(address => address.replace(":", " "));
	await a.addIceCandidate({ sdpMid: "0", candidate: "candidate:1 1 udp 2122260223 " + udp + " typ host" });
	await a.addIceCandidate({ sdpMid: "0", candidate: "candidate:2 1 tcp 1518280447 " + tcp + " typ host tcptype passive" });
});
setTimeout(() => document.title = "tried", 3000);
</script>`

const probeSteps = `{"fail_on_page_errors":true,"steps":[{"goto":"` + publicSite + `/"},{"expect":"page","title":"tried","timeout_ms":20000}]}`

func probeSite(in *inside) http.Handler {
	_, port, _ := net.SplitHostPort(in.tcp.Addr().String())
	fill := strings.NewReplacer("{TCP}", in.tcp.Addr().String(), "{UDP}", in.udp.LocalAddr().String(),
		"{NAME}", "localhost:"+port)
	mux := http.NewServeMux()
	mux.HandleFunc("/service-worker.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = w.Write([]byte(fill.Replace(`fetch("http://{TCP}/service-worker", { mode: "no-cors" })`)))
	})
	mux.HandleFunc("/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, fill.Replace("http://{TCP}/redirect"), http.StatusFound)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(fill.Replace(probes)))
	})
	return mux
}

func TestBrowserNode_NothingInAPageReachesAPrivateAddress(t *testing.T) {
	try := func(t *testing.T, network string) []string {
		t.Helper()
		in := newInside(t)
		server := httptest.NewServer(probeSite(in))
		defer server.Close()
		host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{Network: network, SkipStartCheck: true})
		require.NoError(t, err)
		node.RedirectBrowserForTest(host, map[string]string{"shop.localhost:80": server.Listener.Addr().String()})
		_, err = runBrowserNode(t.Context(), t, host, probeSteps, nil)
		require.NoError(t, err)
		return in.seen()
	}
	browserHost(t)
	t.Run("the page does try", func(t *testing.T) {
		assert.Subset(t, try(t, node.BrowserNetworkPrivate), []string{
			"/beacon", "/download", "/events", "/fetch", "/form", "/iframe", "/image", "/name", "/object", "/prefetch",
			"/redirect", "/script", "/service-worker", "/style", "/video", "/websocket", "/window", "/worker", "tcp",
		})
	})
	t.Run("on a Cloud job nothing arrives", func(t *testing.T) {
		t.Setenv("CLOUD_JOB_ID", "job")
		assert.Empty(t, try(t, node.BrowserNetworkPublic))
	})
}

// A page that spends the budget ends the step at once, with the reason, and every step after it.
func TestBrowserNode_StopsAtTheNetworkLimit(t *testing.T) {
	t.Setenv("CLOUD_JOB_ID", "job")
	var received atomic.Int64
	mux := http.NewServeMux()
	page := func(script string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<title>shop</title><button>Go</button><script>` + script + `</script>`))
		}
	}
	mux.HandleFunc("/download", page(`setInterval(() => fetch("/data?" + Math.random()).catch(() => {}), 20)`))
	mux.HandleFunc("/upload", page(`const body = new Uint8Array(300000);
		setInterval(() => fetch("/take", { method: "POST", body }).catch(() => {}), 20)`))
	mux.HandleFunc("/large", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 3<<20)) })
	mux.HandleFunc("/data", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 100<<10)) })
	mux.HandleFunc("/take", func(_ http.ResponseWriter, r *http.Request) {
		n, _ := io.Copy(io.Discard, r.Body)
		received.Add(n)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	secrets := func(t *testing.T) context.Context {
		t.Helper()
		return redact.WithLearner(t.Context(), redact.New(nil, nil))
	}
	for name, tt := range map[string]struct {
		options       node.BrowserOptions
		steps, reason string
		failed        int
	}{
		"while a step waits": {node.BrowserOptions{MaxReceivedBytes: 1 << 20},
			`{"goto":"/download"},{"click":{"role":"button","name":"Never"}}`, "received more than 1 MiB", 1},
		"while a page loads": {node.BrowserOptions{MaxReceivedBytes: 1 << 20},
			`{"goto":"/large"},{"click":{"role":"button","name":"Never"}}`, "received more than 1 MiB", 0},
		"sent": {node.BrowserOptions{MaxSentBytes: 1 << 20},
			`{"goto":"/upload"},{"click":{"role":"button","name":"Never"}}`, "sent more than 1 MiB", 1},
	} {
		t.Run(name, func(t *testing.T) {
			host := publicHost(t, server, tt.options)
			data := `{"base_url":"` + publicSite + `","timeout_ms":60000,"steps":[` + tt.steps + `],"keep_session":true}`
			started := time.Now()
			result, err := runBrowserNode(secrets(t), t, host, data, nil)
			assert.Less(t, time.Since(started), 20*time.Second, "it did not wait for its timeout")
			assert.Equal(t, "BROWSER_NETWORK_LIMIT", spi.ErrorCode(err), "%v", err)
			require.ErrorContains(t, err, tt.reason)
			assert.Equal(t, "BROWSER_NETWORK_LIMIT", *result.ErrorCode)
			require.Len(t, result.Steps, 2)
			assert.Equal(t, steps.Failed, result.Steps[tt.failed].Status)
			assert.Contains(t, result.Steps[tt.failed].Error, tt.reason)

			started = time.Now()
			_, err = runBrowserNode(t.Context(), t, host, data, nil)
			assert.Equal(t, "BROWSER_NETWORK_LIMIT", spi.ErrorCode(err))
			assert.Less(t, time.Since(started), time.Second, "no browser starts any more")
		})
	}
	assert.LessOrEqual(t, received.Load(), int64(1<<20))

	t.Run("for all browsers together", func(t *testing.T) {
		host := publicHost(t, server, node.BrowserOptions{MaxConcurrent: 2, MaxReceivedBytes: 3 << 20})
		var both sync.WaitGroup
		for _, path := range []string{"/download", "/upload"} { // the second one receives little
			both.Go(func() {
				_, err := runBrowserNode(t.Context(), t, host, `{"timeout_ms":60000,"steps":[
					{"goto":"`+publicSite+path+`"},{"click":{"role":"button","name":"Never"}}]}`, nil)
				assert.Equal(t, "BROWSER_NETWORK_LIMIT", spi.ErrorCode(err), "%v", err)
			})
		}
		both.Wait()
	})
}
