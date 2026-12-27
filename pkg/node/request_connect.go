package node

import (
	"context"
	"errors"
	"net/http/httptrace"
	"sync"
	"time"
)

// connectAttemptFloor is the shortest share of the node's time an attempt gets
// to open its connection (DNS, dial and TLS) before the runner abandons that
// connection and opens a new one. A node whose time, split across the attempts
// it has left, gives less than this keeps one attempt with all of its time.
const connectAttemptFloor = 1500 * time.Millisecond

// errConnectStalled cancels an attempt whose connection did not open within its
// share of the node's time.
var errConnectStalled = errors.New("the connection did not open within its share of the node's time")

// connectBound abandons an attempt whose connection does not open within its
// share of the node's time. A request is never written before its connection
// opens, so an attempt abandoned this way sent nothing and any method may be
// sent again: a stalled dial or TLS handshake no longer spends the whole node
// timeout on one connection.
type connectBound struct {
	mu          sync.Mutex
	cancel      context.CancelCauseFunc
	timer       *time.Timer
	connected   bool
	stalled     bool
	wroteHeader bool
}

// boundConnect returns the context for attempt number attempt and the bound on
// its connection. The last attempt, and an attempt whose share of the node's
// time is under connectAttemptFloor, is not bounded.
func boundConnect(ctx context.Context, attempt int) (context.Context, *connectBound) {
	bound := &connectBound{}
	deadline, ok := ctx.Deadline()
	attemptsLeft := requestTransportAttempts - attempt + 1
	if !ok || attemptsLeft <= 1 {
		return ctx, bound
	}
	share := time.Until(deadline) / time.Duration(attemptsLeft)
	if share < connectAttemptFloor {
		return ctx, bound
	}
	attemptCtx, cancel := context.WithCancelCause(ctx)
	bound.cancel = cancel
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			bound.mu.Lock()
			defer bound.mu.Unlock()
			bound.connected = true
			bound.timer.Stop()
		},
		WroteHeaders: func() {
			bound.mu.Lock()
			defer bound.mu.Unlock()
			bound.wroteHeader = true
		},
	}
	bound.mu.Lock()
	defer bound.mu.Unlock()
	bound.timer = time.AfterFunc(share, func() {
		bound.mu.Lock()
		defer bound.mu.Unlock()
		if bound.connected {
			return
		}
		bound.stalled = true
		cancel(errConnectStalled)
	})
	return httptrace.WithClientTrace(attemptCtx, trace), bound
}

// settle stops the bound once the attempt has an answer. The attempt context
// stays open so the response body can still be read; it ends with the node's.
func (b *connectBound) settle() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.timer != nil {
		b.timer.Stop()
	}
}

// stalledUnsent reports whether the bound abandoned the attempt before any of
// its request was written, while the node still has time left.
func (b *connectBound) stalledUnsent(nodeCtx context.Context) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.stalled && !b.wroteHeader && nodeCtx.Err() == nil
}
