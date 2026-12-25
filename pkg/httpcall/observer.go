package httpcall

import (
	"context"
	"net"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Event is one finished outbound HTTP call, as an Observer sees it. It holds
// where the call went and how it ended, never the URL's query string, its
// headers or a body.
type Event struct {
	NodeID string
	Method string
	// Host is the target host name without its port.
	Host string
	// Port is the port the connection used or, when none was made, the port
	// the URL names or its scheme's default.
	Port int
	// PathTemplate is the path of the node's URL before template resolution.
	PathTemplate string
	// RemoteIP is the address the connection reached, empty when no connection
	// was made (a DNS failure, a refused Cloud address).
	RemoteIP string
	// StatusCode is 0 when no response arrived; TransportError then says why.
	StatusCode     int
	TransportError spi.HTTPCallErrorClass
	StartedAt      time.Time
	DurationMs     int64
	// ResponseBytes is the body size read, nil for a streamed response (SSE).
	ResponseBytes *int64
}

// Observer receives every finished call of an execution. It runs on the
// goroutine of the node that sent the call, so it must be quick and safe for
// concurrent use.
type Observer func(Event)

// WithObserver returns ctx carrying observer. Calls started on ctx or a
// context derived from it are reported to observer when they finish.
func WithObserver(ctx context.Context, observer Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

func observerFrom(ctx context.Context) Observer {
	if ctx == nil {
		return nil
	}
	observer, _ := ctx.Value(observerKey{}).(Observer)
	return observer
}

func (r record) event(port int) Event {
	hostname := r.key.host
	if name, _, err := net.SplitHostPort(hostname); err == nil {
		hostname = name
	}
	return Event{
		NodeID:         r.key.nodeID,
		Method:         r.key.method,
		Host:           hostname,
		Port:           port,
		PathTemplate:   r.key.pathTemplate,
		RemoteIP:       r.remoteIP,
		StatusCode:     r.statusCode,
		TransportError: r.transportErr,
		StartedAt:      r.startedAt,
		DurationMs:     r.durationMs,
		ResponseBytes:  r.responseBytes,
	}
}
