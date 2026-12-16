package node_test

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// stallingDialer makes the first stalls dials to addr hang until their context
// ends, like a dial or TLS handshake that never completes, then dials the host
// network.
func stallingDialer(t *testing.T, addr string, stalls int32) *atomic.Int32 {
	t.Helper()
	var dials atomic.Int32
	var dialer net.Dialer
	netdial.Set(func(ctx context.Context, network, target string) (net.Conn, error) {
		if target == addr && dials.Add(1) <= stalls {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return dialer.DialContext(ctx, network, target)
	})
	t.Cleanup(func() { netdial.Set(nil) })
	return &dials
}

func postWithTimeout(t *testing.T, url string, timeoutMs int) (*httpcall.Collector, error) {
	t.Helper()
	reqNode := &node.RequestNode{
		ID: "call", NodeType: spi.KindRequest,
		Data: node.RequestData{Method: http.MethodPost, URL: url, Body: map[string]any{"a": 1}, Timeout: timeoutMs},
	}
	collector := httpcall.NewCollector()
	ctx := httpcall.WithCollector(context.Background(), collector)
	_, err := reqNode.Execute(spi.ExecutionContext{Ctx: ctx})
	return collector, err
}

func TestRequestNode_ResendsAPostWhoseConnectionStalledBeforeOpening(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	dials := stallingDialer(t, server.Listener.Addr().String(), 1)

	started := time.Now()
	collector, err := postWithTimeout(t, server.URL+"/items", 6000)

	require.NoError(t, err, "the stalled connection carried no request, so the POST is sent again")
	assert.Equal(t, int32(2), dials.Load())
	assert.Equal(t, int32(1), hits.Load(), "the server saw the POST once")
	assert.Less(t, time.Since(started), 4*time.Second, "the first attempt gave up after its share of the 6 s")
	require.Len(t, collector.Groups(), 1)
	assert.Equal(t, 2, collector.Groups()[0].Count(), "the abandoned attempt stays visible")
}

func TestRequestNode_KeepsOneAttemptWhenItsShareIsUnderTheFloor(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(server.Close)
	dials := stallingDialer(t, server.Listener.Addr().String(), 1)

	_, err := postWithTimeout(t, server.URL+"/items", 3000)

	userErr, ok := spi.AsUserError(err)
	require.True(t, ok)
	assert.Equal(t, "REQUEST_TIMEOUT", userErr.Code,
		"a 3 s node splits into 1 s shares, under the floor: one attempt as before")
	assert.Equal(t, int32(1), dials.Load())
}
