// Package netdial holds the dialer that flow steps use to reach their targets.
//
// A self-hosted runner that joins a private network (a Tailscale tailnet)
// installs its dialer once at startup with Set. Request, SSE, Postgres and
// Redis steps then dial through it. Calls to the Echopoint control plane never
// use it. With no dialer set, steps dial the host network as before.
//
// The package imports no network implementation, so modules that embed the
// runner engine do not inherit one.
package netdial

import (
	"context"
	"net"
	"net/http"
	"sync/atomic"
)

// DialFunc opens a connection to addr ("host:port") on network ("tcp", ...).
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

type installed struct {
	dial      DialFunc
	transport *http.Transport
}

//nolint:gochecknoglobals // one dialer per process, set at startup before any step runs
var current atomic.Pointer[installed]

// Set installs the dialer for flow step targets. Call it before the runner
// claims work. Set(nil) removes it.
func Set(dial DialFunc) {
	if dial == nil {
		current.Store(nil)
		return
	}
	transport := &http.Transport{}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = base.Clone()
	}
	transport.DialContext = dial
	current.Store(&installed{dial: dial, transport: transport})
}

// Get returns the installed dialer, or nil when steps dial the host network.
func Get() DialFunc {
	if state := current.Load(); state != nil {
		return state.dial
	}
	return nil
}

// Transport returns the HTTP transport that dials through the installed
// dialer, shared by every step so connections are reused, or nil when none is
// installed.
func Transport() *http.Transport {
	if state := current.Load(); state != nil {
		return state.transport
	}
	return nil
}
