package node_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// countingDialer counts the dials to one address and dials the host network.
func countingDialer(t *testing.T, addr string) *atomic.Int32 {
	t.Helper()
	var dials atomic.Int32
	var dialer net.Dialer
	netdial.Set(func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == addr {
			dials.Add(1)
		}
		return dialer.DialContext(ctx, network, target)
	})
	t.Cleanup(func() { netdial.Set(nil) })
	return &dials
}

func TestTargetHTTPClient_DialsThroughTheInstalledDialer(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	dials := countingDialer(t, server.Listener.Addr().String())

	response, err := node.TargetHTTPClientForTest("n1", server.URL).Get(server.URL)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, int32(1), dials.Load(), "a request step dials its target through the dialer")

	response, err = node.ControlPlaneHTTPClientForTest().Get(server.URL)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	assert.Equal(t, int32(1), dials.Load(), "control-plane calls keep the host network")
}

func TestTargetHTTPClient_ReusesConnectionsAcrossSteps(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(server.Close)
	dials := countingDialer(t, server.Listener.Addr().String())

	for range 2 {
		response, err := node.TargetHTTPClientForTest("n1", server.URL).Get(server.URL)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, response.Body)
		require.NoError(t, response.Body.Close())
	}
	assert.Equal(t, int32(1), dials.Load(), "two steps to one host share a kept-alive connection")
}

func TestDatabaseDialer_DialsThroughTheInstalledDialer(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	dials := countingDialer(t, listener.Addr().String())

	conn, err := node.DatabaseDialForTest(context.Background(), time.Second, "tcp", listener.Addr().String())
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	assert.Equal(t, int32(1), dials.Load())
}

func TestTargetHTTPClient_WithoutADialerUsesTheHostNetwork(t *testing.T) {
	netdial.Set(nil)
	client := node.BareTargetHTTPClientForTest()
	assert.Nil(t, client.Transport)
}
