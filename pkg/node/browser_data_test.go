package node_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const goToExample = `"steps":[{"goto":"https://example.com"}]`

func TestBrowserNode_ValidatesThePageSettings(t *testing.T) {
	manyMocks := strings.TrimSuffix(strings.Repeat(`{"url":"**/api","status":500},`, 50), ",")
	for _, tt := range []struct {
		name    string
		data    string
		wantErr string
	}{
		{"all of them", `{"base_url":"{{shop}}","device":"iPhone 15","color_scheme":"dark","clock":"2026-12-24T09:00:00Z",
			"geolocation":{"latitude":48.85,"longitude":2.35},"permissions":["clipboard-read","geolocation"],
			"http_credentials":{"username":"ada","password":"{{password}}"},
			"mocks":[{"url":"/api/stock","json":{"id":12345678901234567890,"left":null}}],
			"overlays":[{"when":"dialog \"Cookies\"","click":{"role":"button"}}],
			"fail_on_page_errors":{"allow":["Error: x",{"contains":"{{known}}"},{"matches":"^Chunk"}]},
			"steps":[{"goto":"/"},{"go":"back"}]}`, ""},
		{"settings without a value", `{"device":"","color_scheme":"","clock":"","geolocation":null,"http_credentials":null,
			"mocks":[],"overlays":null,"permissions":[],"fail_on_page_errors":null,` + goToExample + `}`, ""},
		{"every error of a page counts", `{"fail_on_page_errors":true,` + goToExample + `}`, ""},
		{"no error of a page counts", `{"fail_on_page_errors":false,` + goToExample + `}`, ""},
		{"a wrong key for the errors to allow",
			`{"fail_on_page_errors":{"alow":["x"]},` + goToExample + `}`, "fail_on_page_errors.alow"},
		{"no errors to allow", `{"fail_on_page_errors":{"allow":[]},` + goToExample + `}`, "the list is empty"},
		{"too many errors to allow", `{"fail_on_page_errors":{"allow":[` +
			strings.TrimSuffix(strings.Repeat(`"x",`, 101), ",") + `]},` + goToExample + `}`, "the limit is 100"},
		{"another way than back and forward", `{"steps":[{"goto":"https://example.com"},{"go":"home"}]}`, "back, forward"},
		{"an unknown device", `{"device":"Pixel 700",` + goToExample + `}`, "Pixel 700"},
		{"a screen that is too large", `{"device":"iPhone 15","viewport":"4000x4000",` + goToExample + `}`, "million pixels"},
		{"an unknown color scheme", `{"color_scheme":"blue",` + goToExample + `}`, "color_scheme"},
		{"a position without a longitude", `{"geolocation":{"latitude":1},` + goToExample + `}`, "geolocation"},
		{"a clock without a zone", `{"clock":"2026-12-24T09:00:00",` + goToExample + `}`, "time zone"},
		{"the camera of the host", `{"permissions":["camera"],` + goToExample + `}`, `permission "camera"`},
		{"the network of the host", `{"permissions":["local-network-access"],` + goToExample + `}`, "local-network-access"},
		{"the position of the host", `{"permissions":["geolocation"],` + goToExample + `}`, "needs the position"},
		{"a password in the flow",
			`{"http_credentials":{"username":"ada","password":"hunter2"},` + goToExample + `}`, "name of an input"},
		{"a login with an unknown key",
			`{"http_credentials":{"username":"ada","password":"{{p}}","realm":"x"},` + goToExample + `}`, "realm"},
		{"a mock without an answer", `{"mocks":[{"url":"**/api"}],` + goToExample + `}`, "mock needs"},
		{"a mock from a file of the host", `{"mocks":[{"url":"**/api","file":"/etc/passwd"}],` + goToExample + `}`, "file"},
		{"a mock that is a page",
			`{"mocks":[{"url":"**/api","body":"<b>","content_type":"text/html"}],` + goToExample + `}`, "page or a script"},
		{"fifty mocks", `{"mocks":[` + manyMocks + `],` + goToExample + `}`, ""},
		{"a mock in a step counts too", `{"mocks":[` + manyMocks + `],"steps":[{"goto":"https://example.com"},
			{"mock":{"url":"**/api","abort":true}}]}`, "51 mocks, at most 50"},
		{"an overlay that nothing closes", `{"overlays":[{"when":{"text":"Hi"}}],` + goToExample + `}`, "needs click"},
		{"an overlay with an unknown key",
			`{"overlays":[{"when":{"text":"Hi"},"click":{"text":"x"},"page":"a"}],` + goToExample + `}`, "page"},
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

// A flow is decoded, encoded and decoded again on its way: nothing may change.
func TestBrowserData_KeepsEveryFieldInJSON(t *testing.T) {
	const data = `{"base_url":"https://shop.example","device":"Pixel 7","viewport":"400x800","locale":"fr-CA",` +
		`"timezone":"Europe/Paris","color_scheme":"dark","geolocation":{"latitude":0,"longitude":-73.57},` +
		`"permissions":["notifications"],"clock":"2026-12-24T09:00:00Z",` +
		`"http_credentials":{"username":"ada","password":"{{p}}","origin":"https://login.example"},` +
		`"mocks":[{"url":"**/a","status":201,"headers":{"X-Total":"3"},"json":[{"id": 12345678901234567890, "b": null}]},` +
		`{"url":"**/b","delay":"1.5s","times":2}],` +
		`"overlays":[{"when":{"text":"Hi"},"click":{"text":"Close"},"frame":{"title":"Ads"}}],` +
		`"fail_on_page_errors":{"allow":["Error: x",{"contains":"y"},{"matches":"^z"}]},` +
		`"steps":[{"drag":{"text":"A"},"to":{"text":"B"}},{"clock":{"run_for":"10s"}},{"go":"back"}],"timeout_ms":5000}`
	var decoded node.BrowserData
	require.NoError(t, json.Unmarshal([]byte(data), &decoded))
	encoded, err := json.Marshal(decoded)
	require.NoError(t, err)
	assert.JSONEq(t, data, string(encoded))
	assert.Contains(t, string(encoded), "12345678901234567890")

	for written, want := range map[string]string{"true": "{}", "{}": "{}", "false": "", "null": ""} {
		var short node.BrowserData
		require.NoError(t, json.Unmarshal([]byte(`{"fail_on_page_errors":`+written+`,`+goToExample+`}`), &short))
		encoded, err = json.Marshal(short)
		require.NoError(t, err)
		if want == "" {
			assert.NotContains(t, string(encoded), "fail_on_page_errors", written)
			continue
		}
		assert.Contains(t, string(encoded), `"fail_on_page_errors":`+want, written)
	}
}

func TestBrowserNode_InputsOfThePageSettings(t *testing.T) {
	n, err := decodeBrowser(t, `{"base_url":"{{shop}}",
		"http_credentials":{"username":"{{user}}","password":"{{login.password}}"},
		"mocks":[{"url":"**/api/{{id}}","json":{"name":"{{name}}"},"headers":{"X-Total":"{{total}}"}}],
		"overlays":[{"when":{"text":"{{banner}}"},"click":{"text":"Close"}}],
		"fail_on_page_errors":{"allow":["{{known}}",{"contains":"{{part}}"},{"matches":"{{pattern}}"}]},
		"steps":[{"goto":"/"},{"mock":{"url":"**/later","body":"{{note}}"}},
			{"click":{"role":"button"},"responds":{"url":"/pay/{{order}}"}}]}`)
	require.NoError(t, err)
	assert.Equal(t, []string{"banner", "id", "known", "login.password", "name", "note", "order", "part", "pattern",
		"shop", "total", "user"}, n.InputSchema())
}

// webApp is a page that shows what the browser tells it, and asks an API that does not exist.
func webApp(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>Shop</title><meta name="viewport" content="width=device-width">
			<style>#zone{width:200px;height:60px;background:#eee}</style>
			<h1>Stock</h1><p id="stock"></p><p id="width"></p><p id="scheme"></p><p id="where"></p><p id="time"></p>
			<button id="order">Order</button><button id="copy">Copy</button><p id="done"></p>
			<div id="card">Card</div><div id="zone">Archive</div><p id="dropped"></p>
			<dialog id="banner"><p>Cookies</p><button onclick="banner.close()">Reject all</button></dialog>
			<script>
				const show = (id, text) => document.getElementById(id).textContent = text;
				fetch("/api/stock").then(r => r.json()).then(s => show("stock", s.name + ": " + s.left));
				show("width", innerWidth + " " + matchMedia("(pointer: coarse)").matches);
				show("scheme", matchMedia("(prefers-color-scheme: dark)").matches ? "dark" : "light");
				navigator.geolocation.getCurrentPosition(p => show("where", p.coords.latitude + "," + p.coords.longitude));
				show("time", new Date().toISOString().slice(0, 10));
				setTimeout(() => show("time", "session ended"), 30 * 60 * 1000);
				order.onclick = async () => { const r = await fetch("/api/order", { method: "POST" }); show("done", "order " + r.status) };
				copy.onclick = async () => { await navigator.clipboard.writeText("A-1042"); show("done", "copied " + await navigator.clipboard.readText()) };
				let held; card.onmousedown = e => { held = true; e.preventDefault() };
				zone.onmouseup = () => show("dropped", held ? "archived" : "");
				banner.show();
			</script>`))
	})
	mux.HandleFunc("/api/", http.NotFound)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// One flow uses everything that a step file of saltimbanque v0.2.0 adds.
func TestBrowserNode_RunsAWebAppWithMocksOnAPhone(t *testing.T) {
	host, server := browserHost(t), webApp(t)
	result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"{{app}}","device":"Pixel 7","color_scheme":"dark",
		"geolocation":{"latitude":45.5,"longitude":-73.57},"permissions":["clipboard-read","clipboard-write"],
		"clock":"2030-01-02T09:00:00Z","timezone":"UTC",
		"mocks":[{"url":"/api/stock","json":{"name":"{{product}}","left":3}}],
		"overlays":[{"when":{"text":"Cookies"},"click":{"role":"button","name":"Reject all"}}],
		"steps":[
			{"goto":"/","responds":{"url":"/api/stock","status":200}},
			{"expect":{"css":"#stock"},"text":"Tea \"Earl\": 3"},
			{"expect":{"css":"#width"},"text":"412 true"},
			{"expect":{"css":"#scheme"},"text":"dark"},
			{"expect":{"css":"#where"},"text":"45.5,-73.57"},
			{"expect":{"css":"#time"},"text":"2030-01-02"},
			{"clock":{"fast_forward":"30m"}},
			{"expect":{"css":"#time"},"text":"session ended"},
			{"mock":{"url":"**/api/order","method":"POST","status":503,"times":1}},
			{"click":{"role":"button","name":"Order"},"responds":{"url":"/api/order","method":"POST","status":503}},
			{"expect":{"css":"#done"},"text":"order 503"},
			{"click":{"role":"button","name":"Order"},"responds":{"url":"/api/order","status":404}},
			{"click":{"role":"button","name":"Copy"}},
			{"expect":{"css":"#done"},"text":"copied A-1042"},
			{"drag":{"css":"#card"},"to":{"css":"#zone"}},
			{"expect":{"css":"#dropped"},"text":"archived"},
			{"expect":"page","aria":"- heading \"Stock\" [level=1]\n- button \"Order\"\n"},
			{"screenshot":"phone"}]}`,
		map[string]any{"app": server.URL, "product": `Tea "Earl"`})
	require.NoError(t, err)
	for _, step := range result.Steps {
		assert.Equal(t, steps.Passed, step.Status, "step %d", step.Index)
		assert.Empty(t, step.Warnings, "step %d", step.Index)
	}
	require.Len(t, result.Screenshots, 1)
	assert.NotEmpty(t, result.Screenshots[0].Data)
}

// The same page has nine times the pixels on a phone. Its picture is halved, not left out.
func TestBrowserNode_HalvesALargePictureOfADevice(t *testing.T) {
	host := browserHost(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<!doctype html><title>noise</title><meta name="viewport" content="width=device-width">
			<canvas id="noise" width="1000" height="1000" style="width:333px;height:333px"></canvas><script>
				const context = noise.getContext("2d"), image = context.createImageData(1000, 1000);
				for (let i = 0; i < image.data.length; i++) image.data[i] = i % 4 === 3 ? 255 : Math.random() * 256;
				context.putImageData(image, 0, 0);
			</script>`))
	}))
	defer server.Close()
	result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"`+server.URL+`","device":"iPhone 15",
		"steps":[{"goto":"/"},{"screenshot":"noise"}]}`, nil)
	require.NoError(t, err)
	require.Len(t, result.Screenshots, 1)
	assert.Empty(t, result.Screenshots[0].Omitted)
	assert.NotEmpty(t, result.Screenshots[0].Data)
	assert.Equal(t, 393*3/2, result.Screenshots[0].Width)
}

// farConn is a connection that reached another address than it says.
type farConn struct {
	net.Conn

	to string
}

func (c farConn) RemoteAddr() net.Addr { return net.TCPAddrFromAddrPort(netip.MustParseAddrPort(c.to)) }

// Every way of a mock to reach the network goes through the runner's dialer, which refuses
// the metadata service: a mock that only waits, one that is used up, one that redirects.
func TestBrowserNode_AMockOpensNoWayAroundTheAddressPolicy(t *testing.T) {
	host := browserHost(t)
	var secretReads atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>x</title><button>Ask</button><p id="got"></p><script>
			document.querySelector("button").onclick = async () => {
				got.textContent = "";
				got.textContent = await fetch("/api").then(r => r.text(), () => "refused") + " " +
					await fetch("http://metadata.example/token").then(r => r.text(), () => "refused");
			}</script>`))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		secretReads.Add(1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write([]byte("the credentials of the host"))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	var mu sync.Mutex
	dialed := map[string]int{}
	netdial.Set(func(ctx context.Context, network, addr string) (net.Conn, error) {
		mu.Lock()
		dialed[addr]++
		mu.Unlock()
		conn, err := (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
		if err != nil || !strings.HasPrefix(addr, "metadata.example") {
			return conn, err
		}
		return farConn{conn, "169.254.169.254:80"}, nil
	})
	defer netdial.Set(nil)

	for name, mock := range map[string]string{
		"a delay alone": `{"url":"http://metadata.example/**","delay":"10ms"},{"url":"/api","body":"mocked"}`,
		"times that are used up": `{"url":"http://metadata.example/**","status":200,"body":"x","times":1},` +
			`{"url":"/api","body":"mocked"}`,
		"a redirect to a name": `{"url":"/api","status":302,"headers":{"Location":"http://metadata.example/token"}}`,
		"a redirect to the address": `{"url":"/api","status":302,` +
			`"headers":{"Location":"http://169.254.169.254/token","Access-Control-Allow-Origin":"*"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			mu.Lock()
			clear(dialed)
			mu.Unlock()
			_, err := runBrowserNode(t.Context(), t, host, `{"base_url":"http://app.example",
				"mocks":[`+mock+`],"steps":[{"goto":"/"},
				{"click":{"role":"button"}},{"expect":{"css":"#got"},"matches":" .+"},
				{"click":{"role":"button"}},{"expect":{"css":"#got"},"matches":" refused$"}]}`, nil)
			require.NoError(t, err)
			mu.Lock()
			defer mu.Unlock()
			assert.Positive(t, dialed["metadata.example:80"], "the request came to the dialer: %v", dialed)
			assert.Zero(t, dialed["169.254.169.254:80"], "refused before the dial")
		})
	}
	assert.Zero(t, secretReads.Load())
}

// The login goes to the site that the flow names, not to another one that asks for it.
func TestBrowserNode_GivesTheLoginToItsSiteAlone(t *testing.T) {
	host := browserHost(t)
	var stranger atomic.Value
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if login := r.Header.Get("Authorization"); login != "" {
			stranger.Store(login)
		}
		w.Header().Set("WWW-Authenticate", `Basic realm="other"`)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer other.Close()
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if user, password, _ := r.BasicAuth(); user != "ada" || password != "p:w" {
			w.Header().Set("WWW-Authenticate", `Basic realm="staging"`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintf(w, `<h1>Welcome</h1><img src="%s/pixel.png">`, other.URL)
	}))
	defer site.Close()
	data := `{"base_url":"` + site.URL + `","http_credentials":{"username":"ada","password":"{{password}}"},"steps":[
		{"goto":"/"},{"expect":{"role":"heading"},"text":"Welcome"},{"goto":"` + other.URL + `/"}]}`
	result, err := runBrowserNode(t.Context(), t, host, data, map[string]any{"password": "p:w"})
	require.NoError(t, err)
	assert.Equal(t, []string{"the server answered with status 401"}, result.Steps[2].Warnings)
	assert.Nil(t, stranger.Load())

	_, err = runBrowserNode(t.Context(), t, host, data, map[string]any{"password": ""})
	assert.Equal(t, "BROWSER_INPUT_INVALID", spi.ErrorCode(err))
	require.ErrorContains(t, err, "is empty")
}

// A name of a few bytes can stand for a megabyte, and a mock or an overlay can use it many
// times. The node fails before it waits for a browser.
func TestBrowserNode_LimitsItsTextsOnceTheirNamesHaveValues(t *testing.T) {
	repeat := func(text string, n int) string { return strings.TrimSuffix(strings.Repeat(text+",", n), ",") }
	inputs := map[string]any{"big": strings.Repeat("x", 100<<10), "huge": strings.Repeat("x", 900<<10),
		"quotes": strings.Repeat(`"`, 200<<10), "html": strings.Repeat("<b>", 50<<10)}
	for name, tt := range map[string]struct{ data, message string }{
		"one mock": {`{"mocks":[{"url":"**/api","json":[` + repeat(`"{{big}}"`, 3) + `]}],` + goToExample + `}`,
			"the mock **/api is larger than 256 KiB"},
		"a mock without a name": {`{"mocks":[{"url":"**/api","json":[` + repeat("1234567", 40<<10) + `]}],` + goToExample + `}`,
			"larger than 256 KiB"},
		"a mock of a step": {`{"steps":[{"mock":{"url":"**/api","body":"{{big}}{{big}}{{big}}"}}]}`,
			"larger than 256 KiB"},
		"a value that grows in JSON": {`{"mocks":[{"url":"**/api","json":["{{quotes}}"]}],` + goToExample + `}`,
			"larger than 256 KiB"},
		"all mocks": {`{"mocks":[` + repeat(`{"url":"**/api","body":"{{big}} {{big}}"}`, 21) + `],` + goToExample + `}`,
			"larger than 4 MiB together"},
		"overlays": {`{"overlays":[` + repeat(`{"when":{"text":"{{huge}}"},"click":{"text":"x"}}`, 5) + `],` +
			goToExample + `}`, "larger than 4 MiB together"},
		"errors to allow": {`{"fail_on_page_errors":{"allow":[` + repeat(`{"contains":"{{huge}}"}`, 5) + `]},` +
			goToExample + `}`, "larger than 4 MiB together"},
	} {
		t.Run(name, func(t *testing.T) {
			// This host has no place for a browser, so a node that waits for one ends here.
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			_, err := runBrowserNode(ctx, t, &node.BrowserHost{}, tt.data, inputs)
			assert.Equal(t, "BROWSER_INPUT_INVALID", spi.ErrorCode(err))
			require.ErrorContains(t, err, tt.message)
		})
	}

	// Only what the page gets counts, not how the flow writes it.
	host := browserHost(t)
	for name, mock := range map[string]string{
		"quotes in a text": `"body":"{{quotes}}"`,
		"html in JSON":     `"json":{"page":"{{html}}","more":"` + strings.Repeat("<", 60<<10) + `"}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := runBrowserNode(t.Context(), t, host, `{"mocks":[{"url":"**/api",`+mock+`}],
				"steps":[{"goto":"about:blank"}]}`, inputs)
			require.NoError(t, err)
		})
	}
}
