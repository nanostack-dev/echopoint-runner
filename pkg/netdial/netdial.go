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
	"sync/atomic"
)

// DialFunc opens a connection to addr ("host:port") on network ("tcp", ...).
type DialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

//nolint:gochecknoglobals // one dialer per process, set at startup before any step runs
var current atomic.Pointer[DialFunc]

// Set installs the dialer for flow step targets. Call it before the runner
// claims work. Set(nil) removes it.
func Set(dial DialFunc) {
	if dial == nil {
		current.Store(nil)
		return
	}
	current.Store(&dial)
}

// Get returns the installed dialer, or nil when steps dial the host network.
func Get() DialFunc {
	if dial := current.Load(); dial != nil {
		return *dial
	}
	return nil
}
