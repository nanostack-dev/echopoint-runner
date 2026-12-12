package controlplane_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
)

// TestClaimFailsFastOnAStalledConnection reproduces a stalled path to the
// edge: the HTTP/2 connection stays open but stops carrying packets. The claim
// must fail after the PING check, long before the request timeout, so the
// runner retries on a new connection.
func TestClaimFailsFastOnAStalledConnection(t *testing.T) {
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)

	proxy := newFreezingProxy(t, server.Listener.Addr().String())

	client := controlplane.NewRunnerClient(controlplane.Config{
		BaseURL:        "https://" + proxy.addr(),
		OrganizationID: "org_test",
		RunnerAPIKey:   "key",
		RequestTimeout: 30 * time.Second,
	})
	tlsConfig := server.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	controlplane.SetLiveness(client, controlplane.Liveness{
		DialTimeout:         time.Second,
		TLSHandshakeTimeout: time.Second,
		SendPingTimeout:     200 * time.Millisecond,
		PingTimeout:         200 * time.Millisecond,
	}, tlsConfig)

	request := controlplane.ClaimNextRequest{RunnerID: "runner", BootID: uuid.New(), MaxParallelFlows: 1}
	_, err := client.ClaimNext(context.Background(), request)
	require.ErrorIs(t, err, controlplane.ErrNoJobAvailable, "the first claim opens the HTTP/2 connection")

	proxy.freeze()
	startedAt := time.Now()
	_, err = client.ClaimNext(context.Background(), request)
	elapsed := time.Since(startedAt)

	require.Error(t, err)
	require.NotErrorIs(t, err, controlplane.ErrNoJobAvailable)
	require.Less(t, elapsed, 5*time.Second, "a stalled connection must fail on the PING check, not the request timeout")
}

// freezingProxy forwards TCP between a client and a server until freeze; then
// it drops every byte in both directions and keeps the connections open, like
// a path that stopped carrying packets.
type freezingProxy struct {
	listener net.Listener
	frozen   atomic.Bool
	mu       sync.Mutex
	conns    []net.Conn
}

func newFreezingProxy(t *testing.T, target string) *freezingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	proxy := &freezingProxy{listener: listener}
	t.Cleanup(proxy.close)
	go func() {
		for {
			downstream, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			upstream, dialErr := net.Dial("tcp", target)
			if dialErr != nil {
				_ = downstream.Close()
				continue
			}
			proxy.mu.Lock()
			proxy.conns = append(proxy.conns, downstream, upstream)
			proxy.mu.Unlock()
			go proxy.pump(upstream, downstream)
			go proxy.pump(downstream, upstream)
		}
	}()
	return proxy
}

func (p *freezingProxy) addr() string { return p.listener.Addr().String() }

func (p *freezingProxy) freeze() { p.frozen.Store(true) }

func (p *freezingProxy) pump(dst, src net.Conn) {
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if err != nil {
			return
		}
		if p.frozen.Load() {
			continue
		}
		if _, writeErr := dst.Write(buf[:n]); writeErr != nil && !errors.Is(writeErr, net.ErrClosed) {
			return
		}
	}
}

func (p *freezingProxy) close() {
	_ = p.listener.Close()
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.conns {
		_ = conn.Close()
	}
}
