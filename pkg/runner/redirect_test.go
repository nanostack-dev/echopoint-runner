package runner_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	neturl "net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// The tests of redirects run flows against real servers on this machine. Each
// name of the network leads to a server of its own.
const (
	firstHost  = "example.com"
	secondHost = "elsewhere.test"
	queryToken = "token-in-the-first-url"
	flowSecret = "key-that-stays-behind"
)

// sentRequest is a request as a server received it.
type sentRequest struct {
	version           int
	method, url, body string
	header            http.Header
}

type redirectNetwork struct {
	addresses map[string]string

	mu   sync.Mutex
	sent []sentRequest
	// dialed are the names that the dialer was asked for.
	dialed []string
}

// redirectingNetwork gives each host:port of redirects a server, over TLS for
// port 443. A server answers a path in redirects with that status and Location,
// and any other path with 200 and one event.
func redirectingNetwork(t *testing.T, redirects map[string]redirection, hosts ...string) *redirectNetwork {
	t.Helper()
	network := &redirectNetwork{addresses: map[string]string{}}
	var trusted *httptest.Server
	for _, host := range hosts {
		server := httptest.NewUnstartedServer(network.answer(redirects))
		if strings.HasSuffix(host, ":443") {
			server.EnableHTTP2 = true
			server.StartTLS()
			trusted = server
		} else {
			server.Start()
		}
		t.Cleanup(server.Close)
		network.addresses[host] = server.Listener.Addr().String()
	}
	netdial.Set(func(ctx context.Context, kind, addr string) (net.Conn, error) {
		network.mu.Lock()
		network.dialed = append(network.dialed, addr)
		network.mu.Unlock()
		return network.dial(ctx, kind, addr)
	})
	t.Cleanup(func() { netdial.Set(nil) })
	if trusted != nil {
		transport, ok := trusted.Client().Transport.(*http.Transport)
		require.True(t, ok)
		netdial.Transport().TLSClientConfig = transport.TLSClientConfig
	}
	return network
}

// dial leads a name of the network to its server. Another name is refused, as a
// port that nobody listens on is.
func (n *redirectNetwork) dial(ctx context.Context, kind, addr string) (net.Conn, error) {
	local, known := n.addresses[addr]
	if !known {
		local = "127.0.0.1:1"
	}
	return (&net.Dialer{}).DialContext(ctx, kind, local)
}

// cutPath is a path whose server cuts the connection instead of answering.
const cutPath = "/cut"

type redirection struct {
	status   int
	location string
	wait     time.Duration
}

func (n *redirectNetwork) answer(redirects map[string]redirection) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		scheme := "http://"
		if r.TLS != nil {
			scheme = "https://"
		}
		n.mu.Lock()
		n.sent = append(n.sent, sentRequest{
			version: r.ProtoMajor, method: r.Method, url: scheme + r.Host + r.URL.RequestURI(),
			body: string(body), header: r.Header.Clone(),
		})
		n.mu.Unlock()
		if redirect, found := redirects[scheme+r.Host+r.URL.Path]; found {
			time.Sleep(redirect.wait)
			w.Header().Set("Location", redirect.location)
			w.WriteHeader(redirect.status)
			return
		}
		if r.URL.Path == cutPath {
			panic(http.ErrAbortHandler)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: done\n\n")
	}
}

func (n *redirectNetwork) requests() []sentRequest {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.sent)
}

func (n *redirectNetwork) urls() []string {
	var urls []string
	for _, request := range n.requests() {
		urls = append(urls, request.url)
	}
	return urls
}

func redirectHeaders() map[string]string {
	return map[string]string{
		"Authorization": "Bearer " + flowSecret, "Cookie": "session=" + flowSecret,
		"Proxy-Authorization": "Basic " + flowSecret, "X-Api-Key": flowSecret, "X-Tenant": flowSecret,
		"Accept": "text/event-stream", "Accept-Language": "fr", "User-Agent": "flow-agent",
	}
}

// redirectStep is the JSON of a one-node flow whose step follows redirects.
// Fields of data win over the defaults; nil leaves a field out.
func redirectStep(t *testing.T, kind string, data map[string]any) string {
	t.Helper()
	fields := map[string]any{
		"method": http.MethodGet, "url": "http://" + firstHost + "/start?token=" + queryToken,
		"headers": redirectHeaders(), "follow_redirects": true,
	}
	maps.Copy(fields, data)
	maps.DeleteFunc(fields, func(_ string, value any) bool { return value == nil })
	encoded, err := json.Marshal(map[string]any{
		"version": "1.0", "name": "redirect", "edges": []any{},
		"nodes": []any{map[string]any{"id": "call", "type": kind, "data": fields}},
	})
	require.NoError(t, err)
	return string(encoded)
}

// callResult is what the result of the step reports.
type callResult struct {
	ErrorCode  string              `json:"error_code"`
	ErrorText  string              `json:"error_message"`
	Status     int                 `json:"response_status_code"`
	Header     http.Header         `json:"response_headers"`
	HTTPCalls  []spi.HTTPCallGroup `json:"http_calls"`
	encoded    string
	flowFailed error
}

func runRedirect(t *testing.T, definition string, options ...runner.Option) callResult {
	t.Helper()
	result, err := runner.Run(parseFlow(t, definition), nil, options...)
	encoded, encodeErr := json.Marshal(result.ExecutionResults["call"])
	require.NoError(t, encodeErr)
	reported := callResult{encoded: string(encoded), flowFailed: err}
	require.NoError(t, json.Unmarshal(encoded, &reported))
	return reported
}

type stepVariant struct {
	kind string
	data map[string]any
}

// redirectVariants are the kinds of steps that meet a redirect.
func redirectVariants() map[string]stepVariant {
	return map[string]stepVariant{
		"request": {"request", nil},
		"integration": {"request", map[string]any{
			"integration": map[string]any{"id": "stripe", "operation": "GetCustomers"},
		}},
		"sse": {"sse", map[string]any{"max_events": 1}},
	}
}

func TestRedirectToAnotherOriginLeavesTheHeadersOfTheFlowBehind(t *testing.T) {
	secure := map[string]any{"url": "https://" + firstHost + "/start?token=" + queryToken}
	for name, target := range map[string]struct {
		location string
		data     map[string]any
	}{
		"another host":          {location: "http://" + secondHost + "/end"},
		"a subdomain":           {location: "http://api." + firstHost + "/end"},
		"another port":          {location: "http://" + firstHost + ":8080/end"},
		"https to http":         {location: "http://" + firstHost + "/end", data: secure},
		"https of another port": {location: "https://" + firstHost + ":8443/end", data: secure},
		"without a scheme":      {location: "//" + secondHost + "/end"},
	} {
		for kind, variant := range redirectVariants() {
			t.Run(name+"/"+kind, func(t *testing.T) {
				moved := redirection{status: http.StatusFound, location: target.location}
				network := redirectingNetwork(t, map[string]redirection{
					"http://" + firstHost + "/start": moved, "https://" + firstHost + "/start": moved,
				}, firstHost+":80", firstHost+":443", "api."+firstHost+":80", firstHost+":8080", secondHost+":80")
				network.addresses[firstHost+":8443"] = network.addresses[firstHost+":443"]
				data := maps.Clone(target.data)
				if data == nil {
					data = map[string]any{}
				}
				maps.Copy(data, variant.data)

				result := runRedirect(t, redirectStep(t, variant.kind, data))

				require.NoError(t, result.flowFailed)
				sent := network.requests()
				require.Len(t, sent, 2)
				assert.Equal(t, flowSecret, sent[0].header.Get("X-Api-Key"))
				assert.True(t, strings.HasSuffix(sent[1].url, "/end"), sent[1].url)
				assert.Equal(t, http.Header{
					"Accept": {"text/event-stream"}, "Accept-Language": {"fr"}, "User-Agent": {"flow-agent"},
					"Accept-Encoding": {"gzip"},
				}, sent[1].header)
			})
		}
	}
}

func TestRedirectAtTheSameOriginKeepsTheHeadersAndAddsNoReferer(t *testing.T) {
	for name, location := range map[string]string{
		"a path":                  "/end",
		"the same address":        "http://" + firstHost + "/end",
		"the default port":        "http://" + firstHost + ":80/end",
		"other letters":           "http://EXAMPLE.com/end",
		"an upgrade to https":     "https://" + firstHost + "/end",
		"an upgrade to port 443":  "https://" + firstHost + ":443/end",
		"another user in the URL": "http://intruder:" + "pw@" + firstHost + "/end",
	} {
		for kind, variant := range redirectVariants() {
			t.Run(name+"/"+kind, func(t *testing.T) {
				network := redirectingNetwork(t, map[string]redirection{
					"http://" + firstHost + "/start": {status: http.StatusFound, location: location},
				}, firstHost+":80", firstHost+":443")
				network.addresses["EXAMPLE.com:80"] = network.addresses[firstHost+":80"]

				result := runRedirect(t, redirectStep(t, variant.kind, variant.data))

				require.NoError(t, result.flowFailed)
				sent := network.requests()
				require.Len(t, sent, 2)
				for name, value := range redirectHeaders() {
					assert.Equal(t, value, sent[1].header.Get(name), name)
				}
				assert.NotContains(t, sent[1].header, "Referer")
			})
		}
	}
}

// Two names that look alike, or that Unicode calls equal, are still two hosts.
func TestRedirectToALookalikeHostLeavesTheHeadersBehind(t *testing.T) {
	for name, hosts := range map[string][2]string{
		"another Greek sigma": {"βόλος.test", "βόλοσ.test"},
		"the Kelvin sign":     {"kelvin.test", "\u212aelvin.test"},
		"a dot at the end":    {firstHost, firstHost + "."},
	} {
		t.Run(name, func(t *testing.T) {
			var sent []http.Header
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent = append(sent, r.Header.Clone())
				if len(sent) == 1 {
					w.Header().Set("Location", "http://"+hosts[1]+"/end")
					w.WriteHeader(http.StatusFound)
				}
			}))
			t.Cleanup(server.Close)
			netdial.Set(func(ctx context.Context, kind, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, kind, server.Listener.Addr().String())
			})
			t.Cleanup(func() { netdial.Set(nil) })

			result := runRedirect(t, redirectStep(t, "request", map[string]any{"url": "http://" + hosts[0] + "/start"}))

			require.NoError(t, result.flowFailed)
			require.Len(t, sent, 2)
			assert.Equal(t, flowSecret, sent[0].Get("X-Api-Key"))
			assert.NotContains(t, fmt.Sprint(sent[1]), flowSecret)
		})
	}
}

// The other host chose the address that the chain comes back to, so it must not
// get the key of the flow sent there.
func TestRedirectBackToTheFirstHostStaysWithoutTheHeaders(t *testing.T) {
	network := redirectingNetwork(t, map[string]redirection{
		"http://" + firstHost + "/start": {status: http.StatusFound, location: "http://" + secondHost + "/turn"},
		"http://" + secondHost + "/turn": {status: http.StatusFound, location: "http://" + firstHost + "/back"},
		"http://" + firstHost + "/back":  {status: http.StatusFound, location: "/end"},
	}, firstHost+":80", secondHost+":80")

	result := runRedirect(t, redirectStep(t, "request", nil))

	require.NoError(t, result.flowFailed)
	sent := network.requests()
	require.Len(t, sent, 4)
	for _, request := range sent[1:] {
		assert.NotContains(t, fmt.Sprint(request.header), flowSecret, request.url)
		assert.NotContains(t, request.header, "Referer")
	}
}

func TestRedirectDoesNotTurnTheUserOfALocationIntoCredentials(t *testing.T) {
	for name, test := range map[string]struct{ url, location, want string }{
		"at another host": {
			"http://" + firstHost + "/start", "http://intruder:pw@" + secondHost + "/end", "",
		},
		"at the same origin": {
			"http://" + firstHost + "/start", "http://intruder:pw@" + firstHost + "/end", "",
		},
		"the user of the flow stays at its origin": {
			"http://flow:pw@" + firstHost + "/start", "http://" + firstHost + "/end", "Basic Zmxvdzpwdw==",
		},
		"the user of the flow does not leave it": {
			"http://flow:pw@" + firstHost + "/start", "http://" + secondHost + "/end", "",
		},
	} {
		t.Run(name, func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusFound, location: test.location},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "request", map[string]any{"url": test.url, "headers": nil}))

			require.NoError(t, result.flowFailed)
			sent := network.requests()
			require.Len(t, sent, 2)
			assert.Equal(t, test.want, sent[1].header.Get("Authorization"))
		})
	}
}

func TestRedirectKeepsOrChangesTheMethodAsTheStatusSays(t *testing.T) {
	body := map[string]any{"name": "Ada"}
	const encoded = `{"name":"Ada"}`
	for _, test := range []struct {
		method     string
		status     int
		wantMethod string
		wantBody   string
	}{
		{http.MethodPost, http.StatusMovedPermanently, http.MethodGet, ""},
		{http.MethodPost, http.StatusFound, http.MethodGet, ""},
		{http.MethodPost, http.StatusSeeOther, http.MethodGet, ""},
		{http.MethodPut, http.StatusSeeOther, http.MethodGet, ""},
		{http.MethodGet, http.StatusSeeOther, http.MethodGet, ""},
		{http.MethodPut, http.StatusMovedPermanently, http.MethodPut, encoded},
		{http.MethodPatch, http.StatusFound, http.MethodPatch, encoded},
		{http.MethodDelete, http.StatusFound, http.MethodDelete, encoded},
		{http.MethodPost, http.StatusTemporaryRedirect, http.MethodPost, encoded},
		{http.MethodPost, http.StatusPermanentRedirect, http.MethodPost, encoded},
		{http.MethodPut, http.StatusPermanentRedirect, http.MethodPut, encoded},
	} {
		t.Run(fmt.Sprint(test.method, " ", test.status), func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: test.status, location: "/end"},
			}, firstHost+":80")

			result := runRedirect(t, redirectStep(t, "request", map[string]any{"method": test.method, "body": body}))

			require.NoError(t, result.flowFailed)
			sent := network.requests()
			require.Len(t, sent, 2)
			assert.JSONEq(t, encoded, sent[0].body)
			assert.Equal(t, test.wantMethod, sent[1].method)
			assert.Equal(t, test.wantBody, sent[1].body)
			hasContentType := sent[1].header.Get("Content-Type") != ""
			assert.Equal(t, test.wantBody != "", hasContentType, "Content-Type goes with a body")
		})
	}
}

// The body and its headers survive a chain that mixes the statuses.
func TestRedirectKeepsTheBodyThroughAChain(t *testing.T) {
	network := redirectingNetwork(t, map[string]redirection{
		"http://" + firstHost + "/start": {status: http.StatusFound, location: "/a"},
		"http://" + firstHost + "/a":     {status: http.StatusTemporaryRedirect, location: "/b"},
		"http://" + firstHost + "/b":     {status: http.StatusMovedPermanently, location: "/end"},
	}, firstHost+":80")

	result := runRedirect(t, redirectStep(t, "request", map[string]any{
		"method": http.MethodPut, "body": map[string]any{"a": 1},
	}))

	require.NoError(t, result.flowFailed)
	sent := network.requests()
	require.Len(t, sent, 4)
	for _, request := range sent {
		assert.Equal(t, http.MethodPut, request.method, request.url)
		assert.JSONEq(t, `{"a":1}`, request.body, request.url)
		assert.Equal(t, "application/json", request.header.Get("Content-Type"))
		assert.Equal(t, flowSecret, request.header.Get("X-Api-Key"))
		assert.NotContains(t, request.header, "Referer")
	}
}

func TestRedirectWithABodyIsNotFollowedToAnotherOrigin(t *testing.T) {
	for _, test := range []struct {
		method string
		status int
	}{
		{http.MethodPost, http.StatusTemporaryRedirect},
		{http.MethodPost, http.StatusPermanentRedirect},
		{http.MethodPut, http.StatusFound},
	} {
		t.Run(fmt.Sprint(test.method, " ", test.status), func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: test.status, location: "http://" + secondHost + "/end"},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "request", map[string]any{
				"method": test.method, "body": map[string]any{"a": 1},
			}))

			require.NoError(t, result.flowFailed)
			assert.Equal(t, test.status, result.Status)
			assert.Equal(t, "http://"+secondHost+"/end", result.Header.Get("Location"))
			assert.Len(t, network.requests(), 1)
		})
	}
	for _, status := range []int{http.StatusFound, http.StatusPermanentRedirect} {
		t.Run(fmt.Sprint("without a body it is, ", status), func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: status, location: "http://" + secondHost + "/end"},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "request", map[string]any{"method": http.MethodDelete}))

			require.NoError(t, result.flowFailed)
			sent := network.requests()
			require.Len(t, sent, 2)
			assert.Equal(t, http.MethodDelete, sent[1].method)
		})
	}
}

// Without the field a step does the same on every runner as with false.
func TestAStepThatDoesNotFollowGivesTheAnswerItself(t *testing.T) {
	runners := map[string]func(*testing.T, map[string]redirection, ...string) *redirectNetwork{
		"on a runner of your own": redirectingNetwork, "in a Cloud job": cloudNetwork,
	}
	for where, network := range runners {
		for setting, follow := range map[string]any{"absent": nil, "false": false} {
			for name, location := range map[string]string{
				"another host":         "http://" + secondHost + "/end?code=abc",
				"the same host":        "/end",
				"the scheme of an app": "app.example:/callback?code=abc",
				"not an address":       "http://" + secondHost + "/%zz",
			} {
				t.Run(where+"/"+setting+"/"+name, func(t *testing.T) {
					network := network(t, map[string]redirection{
						"http://" + firstHost + "/start": {status: http.StatusFound, location: location},
					}, firstHost+":80", secondHost+":80")

					result := runRedirect(t, redirectStep(t, "request", map[string]any{"follow_redirects": follow}))

					require.NoError(t, result.flowFailed)
					assert.Equal(t, http.StatusFound, result.Status)
					assert.Equal(t, location, result.Header.Get("Location"))
					assert.Len(t, network.requests(), 1)
				})
			}
		}
	}
}

// No web address, so also a step that follows has nowhere to go.
func TestRedirectToNoWebAddressIsTheResult(t *testing.T) {
	for _, location := range []string{
		"ftp://files.test/?code=" + queryToken, "app.example:/callback", "http:///end", "http://" + secondHost + "/%zz",
	} {
		t.Run(location, func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusFound, location: location},
			}, firstHost+":80")

			result := runRedirect(t, redirectStep(t, "request", nil))

			require.NoError(t, result.flowFailed)
			assert.Equal(t, http.StatusFound, result.Status)
			assert.Equal(t, location, result.Header.Get("Location"))
			assert.Len(t, network.requests(), 1)
		})
	}
}

func withChecks(t *testing.T, definition string, checks string) string {
	t.Helper()
	const kind = `"id":"call",`
	require.Contains(t, definition, kind)
	return strings.Replace(definition, kind, kind+checks+",", 1)
}

const (
	statusIs200 = `{"extractor_type":"status_code","operator_type":"equals","operator_data":{"value":"200"}}`
	statusIs302 = `{"extractor_type":"status_code","operator_type":"equals","operator_data":{"value":"302"}}`
	// A step that only wants no error meets a 302 without noticing it.
	statusBelow400 = `{"extractor_type":"status_code","operator_type":"less_than","operator_data":{"value":400}}`
	bodyIsDone     = `{"extractor_type":"body","operator_type":"contains","operator_data":{"value":"done"}}`
	hintOfField    = "set follow_redirects: true to follow redirects"
)

func TestAFailedCheckSaysThatTheServerRedirected(t *testing.T) {
	elsewhere := "http://" + secondHost + "/end?token=" + queryToken
	for name, test := range map[string]struct {
		checks   string
		data     map[string]any
		status   int
		location string
		wantHint string
	}{
		"status": {
			checks: `"assertions":[` + statusIs200 + `]`, location: elsewhere,
			wantHint: "actual=302. The server redirected to " + secondHost + " and the step did not follow: " + hintOfField,
		},
		"status, within the host": {
			checks: `"assertions":[` + statusIs200 + `]`, location: "/login", wantHint: "redirected to " + firstHost + " and",
		},
		"status, after a wider check of it": {
			checks: `"assertions":[` + statusBelow400 + `,` + statusIs200 + `]`, location: elsewhere, wantHint: hintOfField,
		},
		"user of the Location": {
			checks: `"assertions":[` + statusIs200 + `]`, location: "http://" + queryToken + ":pw@" + secondHost + "/end",
			wantHint: "redirected to " + secondHost + " and",
		},
		"body":   {checks: `"assertions":[` + bodyIsDone + `]`, location: elsewhere, wantHint: hintOfField},
		"output": {checks: `"outputs":[{"name":"id","extractor":{"type":"json_path","path":"$.id"}}]`, location: elsewhere, wantHint: hintOfField},
		"the redirect was expected": {
			checks: `"assertions":[` + statusIs302 + `,` + bodyIsDone + `]`, location: elsewhere,
		},
		"the step says false": {
			checks: `"assertions":[` + statusIs200 + `]`, location: elsewhere, data: map[string]any{"follow_redirects": false},
		},
		"following would not help": {
			checks: `"assertions":[` + statusIs200 + `]`, location: elsewhere, status: http.StatusTemporaryRedirect,
			data: map[string]any{"method": http.MethodPost, "body": "text"},
		},
		"the step follows, but not with a body": {
			checks: `"assertions":[` + statusIs200 + `]`, location: elsewhere, status: http.StatusPermanentRedirect,
			data: map[string]any{"method": http.MethodPost, "body": "text", "follow_redirects": true},
			wantHint: "actual=308. The server redirected to " + secondHost +
				" and the step did not follow, because a request body is not sent to another origin",
		},
		"the step follows, and expects the redirect of its body": {
			checks:   `"assertions":[` + strings.Replace(statusIs302, "302", "307", 1) + `,` + bodyIsDone + `]`,
			location: elsewhere, status: http.StatusTemporaryRedirect,
			data: map[string]any{"method": http.MethodPost, "body": "text", "follow_redirects": true},
		},
		"an app": {checks: `"assertions":[` + statusIs200 + `]`, location: "app.example:/callback"},
		"no redirect": {
			checks: `"assertions":[` + statusIs200 + `]`, location: elsewhere, status: http.StatusCreated,
		},
	} {
		t.Run(name, func(t *testing.T) {
			status := test.status
			if status == 0 {
				status = http.StatusFound
			}
			redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: status, location: test.location},
			}, firstHost+":80")
			data := map[string]any{"follow_redirects": nil}
			maps.Copy(data, test.data)

			result := runRedirect(t, withChecks(t, redirectStep(t, "request", data), test.checks))

			require.Error(t, result.flowFailed)
			assert.NotContains(t, result.ErrorText+result.flowFailed.Error(), queryToken)
			if test.wantHint == "" {
				assert.NotContains(t, result.ErrorText, "The server redirected")
				return
			}
			assert.Contains(t, result.ErrorText, test.wantHint)
			assert.ErrorContains(t, result.flowFailed, test.wantHint)
		})
	}
}

// The host of the Location can hold a value that the run hides.
func TestTheHintOfARedirectHidesASecretHost(t *testing.T) {
	const secret = "tenant-4711-secret"
	redirectingNetwork(t, map[string]redirection{
		"http://" + firstHost + "/start": {status: http.StatusFound, location: "http://" + secret + ".test/end"},
	}, firstHost+":80")
	definition := withChecks(t, redirectStep(t, "request", map[string]any{
		"follow_redirects": nil, "headers": map[string]any{"X-Tenant": "{{tenant}}"},
	}), `"assertions":[`+statusIs200+`]`)
	logs := captureLogs(t)

	result, err := runner.Run(parseFlow(t, definition, "tenant"), map[string]any{"tenant": secret},
		runner.WithSecretInputKeys([]string{"tenant"}))

	require.ErrorContains(t, err, hintOfField)
	assert.NotContains(t, encodeJSON(t, result)+err.Error()+logs.String(), secret)
}

// The condition of a poll compares the status outside the step that was redirected.
func TestAPollOnTheStatusSaysThatTheServerRedirected(t *testing.T) {
	const secret = "tenant-4711-secret"
	for name, test := range map[string]struct {
		data     map[string]any
		want     string
		wantHint string
	}{
		"no field": {map[string]any{"follow_redirects": nil}, "200", hintOfField},
		"with a body": {
			map[string]any{"method": http.MethodPut, "body": "text"}, "200", "because a request body is not sent",
		},
		"the step says false":       {map[string]any{"follow_redirects": false}, "200", ""},
		"something else was missed": {map[string]any{"follow_redirects": nil}, "never", ""},
	} {
		t.Run(name, func(t *testing.T) {
			redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {
					status: http.StatusFound, location: "http://" + secret + ".test/end",
				},
			}, firstHost+":80")
			field := "status"
			if test.want == "never" {
				field = "host"
			}
			body := withChecks(t, redirectStep(t, "request", test.data), `"outputs":[
				{"name":"status","extractor":{"type":"status_code"}},
				{"name":"host","extractor":{"type":"header","header_name":"Content-Length"}}]`)
			definition := `{"version":"1.0","name":"poll","edges":[],"nodes":[{"id":"until","type":"poll",
				"data":{"interval_ms":1,"max_attempts":2,"body":` + body + `},"assertions":[{"extractor_type":"json_path",
				"extractor_data":{"path":"$['call.` + field + `']"},"operator_type":"equals","operator_data":{"value":"` + test.want + `"}}]}]}`
			logs := captureLogs(t)

			result, err := runner.Run(parseFlow(t, definition, "tenant"), map[string]any{"tenant": secret},
				runner.WithSecretInputKeys([]string{"tenant"}))

			require.ErrorContains(t, err, "poll condition not met after 2 attempts")
			assert.Equal(t, test.wantHint != "", strings.Contains(err.Error(), "The server redirected"), err)
			require.ErrorContains(t, err, test.wantHint)
			assert.NotContains(t, encodeJSON(t, result)+err.Error()+logs.String(), secret)
		})
	}
}

// A redirect holds no stream, so an sse step fails on one that it does not follow.
func TestAStreamThatDoesNotFollowFails(t *testing.T) {
	for setting, follow := range map[string]any{"absent": nil, "false": false} {
		t.Run(setting, func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {
					status: http.StatusFound, location: "http://" + secondHost + "/end?token=" + queryToken,
				},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "sse", map[string]any{"follow_redirects": follow}))

			assert.Equal(t, "SSE_FAILED", result.ErrorCode)
			assert.Contains(t, result.ErrorText, "SSE endpoint returned non-2xx status: 302")
			assert.Equal(t, follow == nil, strings.Contains(result.ErrorText, hintOfField), result.ErrorText)
			assert.NotContains(t, result.ErrorText, queryToken)
			assert.Len(t, network.requests(), 1)
		})
	}
}

// An OAuth sign-in as our own flows do it: authorize answers with a redirect
// that carries the code, and the next step calls that address itself.
func TestASignInReadsTheCodeFromTheRedirectOnEveryRunner(t *testing.T) {
	const definition = `{"version":"1.0","name":"sign-in","nodes":[
		{"id":"authorize","type":"request","data":{"method":"GET","url":"http://example.com/oauth/authorize",
			"query_params":{"state":"client-1","response_type":"code"}},
		 "assertions":[
			{"extractor_type":"status_code","operator_type":"between","operator_data":{"value":[300,399]}},
			{"extractor_type":"header","extractor_data":{"header_name":"Location"},
			 "operator_type":"contains","operator_data":{"value":"code="}}],
		 "outputs":[{"name":"location","extractor":{"type":"header","header_name":"Location"}}]},
		{"id":"follow","type":"request","data":{"method":"GET","url":"{{authorize.location}}"},
		 "assertions":[{"extractor_type":"status_code","operator_type":"between","operator_data":{"value":[200,299]}}]}
	],"edges":[{"id":"e","source":"authorize","target":"follow","type":"success"}]}`
	for where, network := range map[string]func(*testing.T, map[string]redirection, ...string) *redirectNetwork{
		"on a runner of your own": redirectingNetwork, "in a Cloud job": cloudNetwork,
	} {
		t.Run(where, func(t *testing.T) {
			network := network(t, map[string]redirection{
				"http://" + firstHost + "/oauth/authorize": {
					status: http.StatusSeeOther, location: "http://" + secondHost + "/hook?code=made-up&state=client-1",
				},
			}, firstHost+":80", secondHost+":80")

			_, err := runner.Run(parseFlow(t, definition), nil)

			require.NoError(t, err)
			assert.Equal(t, []string{
				"http://example.com/oauth/authorize?response_type=code&state=client-1",
				"http://elsewhere.test/hook?code=made-up&state=client-1",
			}, network.urls(), "the code reaches the hook once")
		})
	}
}

func TestRedirectsStopAfterTen(t *testing.T) {
	for redirects, wantCode := range map[int]string{10: "", 11: "TOO_MANY_REDIRECTS"} {
		t.Run(strconv.Itoa(redirects), func(t *testing.T) {
			hops := map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusFound, location: "/hop1?token=" + queryToken},
			}
			for i := 1; i < redirects; i++ {
				hops[fmt.Sprintf("http://%s/hop%d", firstHost, i)] = redirection{
					status: http.StatusFound, location: fmt.Sprintf("/hop%d?token=%s", i+1, queryToken),
				}
			}
			network := redirectingNetwork(t, hops, firstHost+":80")

			result := runRedirect(t, redirectStep(t, "request", nil))

			assert.Equal(t, wantCode, result.ErrorCode)
			assert.Len(t, network.requests(), 11)
			if wantCode != "" {
				require.ErrorContains(t, result.flowFailed, "Request to example.com was redirected more than 10 times")
				assert.NotContains(t, result.flowFailed.Error()+result.ErrorText, queryToken)
			}
		})
	}
}

func TestRedirectsShareTheTimeLimitOfTheStep(t *testing.T) {
	const wait = 120 * time.Millisecond
	hops := map[string]redirection{}
	for i, path := range []string{"/start", "/a", "/b", "/c"} {
		hops["http://"+firstHost+path] = redirection{http.StatusFound, []string{"/a", "/b", "/c", "/end"}[i], wait}
	}
	redirectingNetwork(t, hops, firstHost+":80")

	started := time.Now()
	result := runRedirect(t, redirectStep(t, "request", map[string]any{"timeout": 300}))

	assert.Equal(t, "REQUEST_TIMEOUT", result.ErrorCode)
	assert.Less(t, time.Since(started), 4*wait)
}

func TestEachHopIsACallOfItsHostThroughTheDialerOfThePrivateNetwork(t *testing.T) {
	network := redirectingNetwork(t, map[string]redirection{
		"http://" + firstHost + "/start": {status: http.StatusFound, location: "http://" + secondHost + "/end"},
	}, firstHost+":80", secondHost+":80")

	result := runRedirect(t, redirectStep(t, "request", nil))

	require.NoError(t, result.flowFailed)
	require.Len(t, result.HTTPCalls, 2)
	assert.Equal(t, firstHost, result.HTTPCalls[0].Host)
	assert.Equal(t, []int{http.StatusFound}, result.HTTPCalls[0].StatusCodes)
	assert.Equal(t, secondHost, result.HTTPCalls[1].Host)
	assert.Equal(t, []int{http.StatusOK}, result.HTTPCalls[1].StatusCodes)
	assert.Equal(t, []string{firstHost + ":80", secondHost + ":80"}, network.dialed)
}

func TestTheCallLimitStopsARedirectThatTheStepAsksFor(t *testing.T) {
	network := redirectingNetwork(t, map[string]redirection{
		"http://" + firstHost + "/start": {status: http.StatusFound, location: "http://" + secondHost + "/end"},
	}, firstHost+":80", secondHost+":80")

	result := runRedirect(t,
		redirectStep(t, "request", nil), runner.WithHTTPCallLimit(1))

	assert.Equal(t, "HTTP_CALL_LIMIT_EXCEEDED", result.ErrorCode)
	assert.Len(t, network.requests(), 1)
}

// The first server has answered a POST, so sending it again could create a
// second resource. Nobody listens on the host that it leads to.
func TestAFailureAfterARedirectRepeatsOnlyWhatMayBeRepeated(t *testing.T) {
	for method, wantSent := range map[string]int{http.MethodPost: 1, http.MethodGet: 3} {
		for _, kind := range []string{"request", "sse"} {
			t.Run(method+"/"+kind, func(t *testing.T) {
				network := redirectingNetwork(t, map[string]redirection{
					"http://" + firstHost + "/start": {status: http.StatusSeeOther, location: "http://down.test/end"},
				}, firstHost+":80")

				result := runRedirect(t, redirectStep(t, kind, map[string]any{"method": method}))

				require.ErrorContains(t, result.flowFailed, "Connection refused by down.test")
				assert.Len(t, network.requests(), wantSent)
			})
		}
	}
}

// The key stays at the origin, so the other host cannot tell a repeated POST.
func TestAnIdempotencyKeyRepeatsAPostOnlyWhereItGoesAlong(t *testing.T) {
	for location, wantStarts := range map[string]int{
		"http://" + firstHost + cutPath: 3, "http://" + secondHost + cutPath: 1,
	} {
		t.Run(location, func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusTemporaryRedirect, location: location},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "request", map[string]any{
				"method": http.MethodPost, "headers": map[string]any{"Idempotency-Key": "key-1"},
			}))

			require.Error(t, result.flowFailed)
			starts := slices.DeleteFunc(network.urls(), func(url string) bool {
				return !strings.Contains(url, "/start")
			})
			assert.Len(t, starts, wantStarts)
		})
	}
}

// Servers behind a proxy report a cut connection as a reset of the HTTP/2 stream.
func TestRedirectsOverHTTP2(t *testing.T) {
	const origin = "https://" + firstHost
	t.Run("the body goes along", func(t *testing.T) {
		network := redirectingNetwork(t, map[string]redirection{
			origin + "/start": {status: http.StatusTemporaryRedirect, location: "/end"},
		}, firstHost+":443")

		result := runRedirect(t, redirectStep(t, "request", map[string]any{
			"url": origin + "/start", "method": http.MethodPost, "body": map[string]any{"a": 1},
		}))

		require.NoError(t, result.flowFailed)
		sent := network.requests()
		require.Len(t, sent, 2)
		assert.Equal(t, 2, sent[1].version)
		assert.JSONEq(t, `{"a":1}`, sent[1].body)
		assert.Equal(t, flowSecret, sent[1].header.Get("X-Api-Key"))
		require.Len(t, result.HTTPCalls, 1)
		assert.Equal(t, 2, result.HTTPCalls[0].Count())
	})
	for method, wantSent := range map[string]int{http.MethodPost: 2, http.MethodGet: 6} {
		for _, kind := range []string{"request", "sse"} {
			t.Run("a reset after a redirect/"+method+"/"+kind, func(t *testing.T) {
				network := redirectingNetwork(t, map[string]redirection{
					origin + "/start": {status: http.StatusSeeOther, location: cutPath},
				}, firstHost+":443")

				result := runRedirect(t, redirectStep(t, kind, map[string]any{
					"url": origin + "/start", "method": method,
				}))

				require.Error(t, result.flowFailed)
				sent := network.requests()
				require.Len(t, sent, wantSent)
				assert.Equal(t, 2, sent[1].version)
			})
		}
	}
}

// cloudNetwork makes this process a Cloud job for which the names of the network
// are public hosts. The dialer of the Cloud job decides about every other one.
func cloudNetwork(t *testing.T, redirects map[string]redirection, hosts ...string) *redirectNetwork {
	t.Helper()
	network := redirectingNetwork(t, redirects, hosts...)
	netdial.Set(nil)
	t.Setenv("CLOUD_JOB_ID", "job-1")
	transport, ok := clouddial.Client().Transport.(*http.Transport)
	require.True(t, ok)
	checked := transport.DialContext
	transport.DialContext = func(ctx context.Context, kind, addr string) (net.Conn, error) {
		if _, known := network.addresses[addr]; known {
			return network.dial(ctx, kind, addr)
		}
		return checked(ctx, kind, addr)
	}
	t.Cleanup(func() {
		transport.CloseIdleConnections()
		transport.DialContext = checked
	})
	return network
}

func TestCloudJobFollowsWhenTheStepSaysSo(t *testing.T) {
	for kind, variant := range redirectVariants() {
		t.Run(kind, func(t *testing.T) {
			network := cloudNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusFound, location: "http://" + secondHost + "/end"},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, variant.kind, variant.data))

			require.NoError(t, result.flowFailed)
			sent := network.requests()
			require.Len(t, sent, 2)
			assert.NotContains(t, fmt.Sprint(sent[1].header), flowSecret)
			assert.NotContains(t, sent[1].header, "Referer")
		})
	}
}

func TestCloudJobRefusesARedirectToALocalAddress(t *testing.T) {
	hit := false
	private := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	t.Cleanup(private.Close)
	_, port, err := net.SplitHostPort(private.Listener.Addr().String())
	require.NoError(t, err)
	for _, target := range []string{
		"127.0.0.1:" + port, "localhost:" + port, "[::1]:" + port, "[::ffff:127.0.0.1]:" + port,
		"169.254.169.254", "10.0.0.1",
	} {
		t.Run(target, func(t *testing.T) {
			network := cloudNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {
					status: http.StatusFound, location: "http://" + secondHost + "/next",
				},
				"http://" + secondHost + "/next": {
					status: http.StatusFound, location: "http://" + target + "/hidden",
				},
			}, firstHost+":80", secondHost+":80")

			result := runRedirect(t, redirectStep(t, "request", nil))

			require.ErrorIs(t, result.flowFailed, clouddial.ErrLocalAddress)
			assert.Equal(t, "CONNECTION_FAILED", result.ErrorCode)
			assert.Len(t, network.requests(), 2)
			assert.False(t, hit)
		})
	}
}

// A server often repeats what it got: here the secret of the first URL is in
// the Location, and so in the URL of the next request.
func TestRedirectReportsNoSecretOfTheFirstURL(t *testing.T) {
	const secret = "s3cret/with +signs&more"
	escaped := neturl.QueryEscape(secret)
	// A sign-in page carries the first URL inside its own query.
	login := func(token string) string {
		return "http://" + secondHost + "/login?next=" + neturl.QueryEscape("http://"+firstHost+"/start?token="+token)
	}
	for name, test := range map[string]struct {
		follow   any
		location string
		failed   bool
	}{
		"the answer itself":    {false, "http://" + secondHost + "/end?token=" + escaped, false},
		"a followed redirect":  {true, "http://" + secondHost + "/end?token=" + escaped, false},
		"a host that is down":  {true, "http://down.test/" + neturl.PathEscape(secret) + "?token=" + escaped, true},
		"not an address":       {true, "http://" + secondHost + "/%zz?token=" + escaped, false},
		"the scheme of an app": {true, "app.example:/callback?token=" + escaped, false},
		"a sign-in":            {false, login(escaped), false},
		"a followed sign-in":   {true, login(escaped), false},
		"a sign-in, lower case": {
			false, strings.NewReplacer("%2F", "%2f", "%2B", "%2b").Replace(login(strings.ToLower(escaped))), false,
		},
		"a sign-in, escaped as a path": {false, login(neturl.PathEscape(secret)), false},
		"a sign-in after a sign-in": {
			false, "http://" + secondHost + "/sso?continue=" + neturl.QueryEscape(login(escaped)), false,
		},
		"a sign-in that is down": {
			true, strings.Replace(login(escaped), secondHost, "down.test", 1), true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			network := redirectingNetwork(t, map[string]redirection{
				"http://" + firstHost + "/start": {status: http.StatusFound, location: test.location},
			}, firstHost+":80", secondHost+":80")
			definition := redirectStep(t, "request", map[string]any{
				"url": "http://" + firstHost + "/start", "query_params": map[string]any{"token": "{{apiToken}}"},
				"headers": map[string]any{"X-Api-Key": "{{apiToken}}"}, "follow_redirects": test.follow,
			})
			logs := captureLogs(t)
			observer := &recordingObserver{}

			result, err := runner.Run(parseFlow(t, definition, "apiToken"), map[string]any{"apiToken": secret},
				runner.WithSecretInputKeys([]string{"apiToken"}), runner.WithObserver(observer))

			require.Equal(t, test.failed, err != nil, "%v", err)
			require.Contains(t, network.requests()[0].url, escaped, "the server got the real value")
			report := encodeJSON(t, result) + encodeJSON(t, observer.nodeResults) + encodeJSON(t, observer.flowResult) +
				logs.String() + fmt.Sprint(err)
			for _, part := range []string{"s3cret", "signs"} {
				assert.NotContains(t, report, part)
			}
		})
	}
}
