package tailnet_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"tailscale.com/ipn"
	"tailscale.com/ipn/store/mem"
	"tailscale.com/net/netns"
	"tailscale.com/tailcfg"
	"tailscale.com/tsnet"
	"tailscale.com/tstest/integration"
	"tailscale.com/tstest/integration/testcontrol"
	"tailscale.com/types/logger"

	"github.com/nanostack-dev/echopoint-runner/cmd/runner/internal/tailnet"
)

const magicDNSDomain = "tail-scale.ts.net"

// startControl runs an in-process coordination server and DERP relay, as
// tsnet's own tests do.
func startControl(t *testing.T) (string, *testcontrol.Server) {
	t.Helper()
	netns.SetEnabled(false)
	t.Cleanup(func() { netns.SetEnabled(true) })

	control := &testcontrol.Server{
		DERPMap:        integration.RunDERPAndSTUN(t, logger.Discard, "127.0.0.1"),
		DNSConfig:      &tailcfg.DNSConfig{Proxied: true},
		MagicDNSDomain: magicDNSDomain,
		Logf:           logger.Discard,
	}
	control.HTTPTestServer = httptest.NewUnstartedServer(control)
	control.HTTPTestServer.Start()
	t.Cleanup(control.HTTPTestServer.Close)
	return control.HTTPTestServer.URL, control
}

// startPrivateAPI joins a second device that serves HTTP only on the tailnet.
func startPrivateAPI(ctx context.Context, t *testing.T, controlURL string) string {
	t.Helper()
	server := &tsnet.Server{
		Dir: t.TempDir(), ControlURL: controlURL, Hostname: "private-api",
		Store: new(mem.Store), Ephemeral: true,
	}
	t.Cleanup(func() { _ = server.Close() })
	status, err := server.Up(ctx)
	require.NoError(t, err)
	listener, err := server.Listen("tcp", ":80")
	require.NoError(t, err)
	httpServer := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, "private")
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = httpServer.Serve(listener) }()
	t.Cleanup(func() { _ = httpServer.Close() })
	return status.TailscaleIPs[0].String()
}

func get(ctx context.Context, t *testing.T, client *http.Client, url string) string {
	t.Helper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	require.NoError(t, err)
	var response *http.Response
	require.Eventually(t, func() bool {
		var doErr error
		response, doErr = client.Do(request)
		return doErr == nil
	}, 30*time.Second, 200*time.Millisecond, "GET %s", url)
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	require.NoError(t, err)
	return string(body)
}

// lockedBuffer collects logs that tsnet goroutines write concurrently.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func clientOver(network *tailnet.Network) *http.Client {
	return &http.Client{Transport: &http.Transport{DialContext: network.Dial}, Timeout: 10 * time.Second}
}

func TestJoin_ReachesTailnetAndHostTargetsAndKeepsOneDevice(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	logs := captureLogs(t)

	controlURL, control := startControl(t)
	privateIP := startPrivateAPI(ctx, t, controlURL)

	publicAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "public")
	}))
	t.Cleanup(publicAPI.Close)

	stateDir := t.TempDir()
	const authKey = "tskey-auth-test-secret"
	network, err := tailnet.Join(ctx, tailnet.Config{
		AuthKey: authKey, StateDir: stateDir, Hostname: "runner", ControlURL: controlURL, AcceptRoutes: true,
	})
	require.NoError(t, err)

	client := clientOver(network)
	assert.Equal(t, "private", get(ctx, t, client, "http://"+privateIP+"/"), "tailnet IP")
	assert.Equal(t, "private", get(ctx, t, client, fmt.Sprintf("http://private-api.%s/", magicDNSDomain)),
		"MagicDNS name")
	assert.Equal(t, "public", get(ctx, t, client, publicAPI.URL), "host network address")

	nodes := control.NumNodes()
	firstKey := deviceKey(t, control, "runner")
	require.NoError(t, network.Close())

	// A restart with only the state directory reuses the stored device.
	network, err = tailnet.Join(ctx, tailnet.Config{StateDir: stateDir, Hostname: "runner", ControlURL: controlURL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = network.Close() })
	assert.Equal(t, "private", get(ctx, t, clientOver(network), "http://"+privateIP+"/"))
	assert.Equal(t, nodes, control.NumNodes(), "a restart registers no new device")
	assert.Equal(t, firstKey, deviceKey(t, control, "runner"), "the same device comes back")

	assert.Contains(t, logs.String(), "joined tailnet")
	assert.NotContains(t, logs.String(), authKey, "the auth key never reaches the logs")
}

func deviceKey(t *testing.T, control *testcontrol.Server, hostname string) string {
	t.Helper()
	return deviceNode(t, control, hostname).Key.String()
}

func deviceNode(t *testing.T, control *testcontrol.Server, hostname string) *tailcfg.Node {
	t.Helper()
	for _, node := range control.AllNodes() {
		if node.Hostinfo.Valid() && node.Hostinfo.Hostname() == hostname {
			return node
		}
	}
	t.Fatalf("no device named %s", hostname)
	return nil
}

func TestJoin_FailsOnAnUnwritableStateDir(t *testing.T) {
	_, err := tailnet.Join(context.Background(), tailnet.Config{StateDir: "/dev/null/tailscale", Hostname: "runner"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ECHOPOINT_TAILSCALE_STATE_DIR")
}

// captureLogs routes the runner log to a buffer for the test.
func captureLogs(t *testing.T) *lockedBuffer {
	t.Helper()
	logs := &lockedBuffer{}
	previous := log.Logger
	//nolint:reassign // the join logs through zerolog's package-global; capturing it is the only way to assert on logs
	log.Logger = zerolog.New(logs).Level(zerolog.DebugLevel)
	t.Cleanup(func() {
		//nolint:reassign // restores the global captured above
		log.Logger = previous
	})
	return logs
}

func TestJoin_FailsDialsFastOnceTheDeviceStopsRunning(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	logs := captureLogs(t)
	controlURL, control := startControl(t)
	publicAPI := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(publicAPI.Close)

	network, err := tailnet.Join(ctx, tailnet.Config{StateDir: t.TempDir(), Hostname: "runner", ControlURL: controlURL})
	require.NoError(t, err)
	t.Cleanup(func() { _ = network.Close() })

	// The device must be polling for map updates to learn of the expiry.
	runnerNode := deviceNode(t, control, "runner")
	require.NoError(t, control.AwaitNodeInMapRequest(ctx, runnerNode.Key))
	control.SetExpireAllNodes(true)
	publicAddr := publicAPI.Listener.Addr().String()
	require.Eventually(t, func() bool {
		conn, dialErr := network.Dial(ctx, "tcp", publicAddr)
		if conn != nil {
			_ = conn.Close()
		}
		return errors.Is(dialErr, tailnet.ErrNotRunning)
	}, time.Minute, 100*time.Millisecond, "an expired device refuses dials")

	started := time.Now()
	_, err = network.Dial(ctx, "tcp", publicAddr)
	require.ErrorIs(t, err, tailnet.ErrNotRunning)
	assert.Less(t, time.Since(started), time.Second, "the dial fails at once instead of waiting for the device")
	assert.Contains(t, logs.String(), "tailnet device is not running")
}

const subnetTarget = "10.99.0.5"

// startSubnetRouter joins a device that advertises 10.99.0.0/24 and answers
// HTTP for 10.99.0.5 itself, standing in for a host behind a subnet router.
func startSubnetRouter(ctx context.Context, t *testing.T, controlURL string, control *testcontrol.Server) {
	t.Helper()
	server := &tsnet.Server{
		Dir: t.TempDir(), ControlURL: controlURL, Hostname: "subnet-router",
		Store: new(mem.Store), Ephemeral: true,
	}
	t.Cleanup(func() { _ = server.Close() })
	status, err := server.Up(ctx)
	require.NoError(t, err)

	route := netip.MustParsePrefix("10.99.0.0/24")
	localClient, err := server.LocalClient()
	require.NoError(t, err)
	_, err = localClient.EditPrefs(ctx, &ipn.MaskedPrefs{
		AdvertiseRoutesSet: true,
		AdvertiseRoutes:    []netip.Prefix{route},
	})
	require.NoError(t, err)
	control.SetSubnetRoutes(status.Self.PublicKey, []netip.Prefix{route})

	target := netip.MustParseAddr(subnetTarget)
	server.RegisterFallbackTCPHandler(func(_, dst netip.AddrPort) (func(net.Conn), bool) {
		if dst.Addr() != target {
			return nil, false
		}
		return func(conn net.Conn) {
			defer func() { _ = conn.Close() }()
			if _, readErr := http.ReadRequest(bufio.NewReader(conn)); readErr != nil {
				return
			}
			_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Length: 6\r\nConnection: close\r\n\r\nsubnet")
		}, true
	})
}

func TestJoin_ReachesAHostBehindASubnetRouter(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	captureLogs(t)
	controlURL, control := startControl(t)
	startSubnetRouter(ctx, t, controlURL, control)

	network, err := tailnet.Join(ctx, tailnet.Config{
		StateDir: t.TempDir(), Hostname: "runner", ControlURL: controlURL, AcceptRoutes: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = network.Close() })

	assert.Equal(t, "subnet", get(ctx, t, clientOver(network), "http://"+subnetTarget+"/"))
}
