package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"
)

// networkLimitError says which part of a networkBudget is spent. It holds nothing of a page.
type networkLimitError struct {
	verb  string
	limit int64
}

func (e *networkLimitError) Error() string {
	const mebibyte = 1 << 20
	limit := fmt.Sprintf("%d bytes", e.limit)
	if e.limit%mebibyte == 0 {
		limit = fmt.Sprintf("%d MiB", e.limit/mebibyte)
	}
	return fmt.Sprintf("the pages %s more than %s, the network limit of all browser steps of this run together",
		e.verb, limit)
}

func isNetworkLimit(err error) bool {
	_, is := errors.AsType[*networkLimitError](err)
	return is
}

// networkBudget is what the browsers of a host may receive and send together. A nil budget has
// no limit.
type networkBudget struct {
	maxReceived, maxSent int64 // 0 is no limit
	received, sent       atomic.Int64

	spent context.Context //nolint:containedctx // it is the life of the budget, not of a call
	spend context.CancelCauseFunc

	mu   sync.Mutex
	open map[*budgetConn]struct{}
}

func newNetworkBudget(maxReceived, maxSent int64) *networkBudget {
	if maxReceived == 0 && maxSent == 0 {
		return nil
	}
	b := &networkBudget{maxReceived: maxReceived, maxSent: maxSent, open: map[*budgetConn]struct{}{}}
	b.spent, b.spend = context.WithCancelCause(context.Background())
	return b
}

// err is a *networkLimitError once the budget is spent.
func (b *networkBudget) err() error {
	if b == nil {
		return nil
	}
	return context.Cause(b.spent)
}

// instead returns the cause of an error that came after the budget was spent: the browser only
// sees that its connections close.
func (b *networkBudget) instead(err error) error {
	if spent := b.err(); err != nil && spent != nil {
		return spent
	}
	return err
}

// within returns a context that also ends when the budget is spent, and the functions detach and
// cancel. After detach only ctx and cancel end it.
func (b *networkBudget) within(ctx context.Context) (context.Context, func(), func()) {
	limited, stop := context.WithCancel(ctx)
	if b == nil {
		return limited, func() {}, stop
	}
	unwatch := context.AfterFunc(b.spent, stop)
	return limited, func() { unwatch() }, func() { unwatch(); stop() }
}

// watch counts what goes through conn, and closes it when the budget is spent.
func (b *networkBudget) watch(conn net.Conn) (net.Conn, error) {
	if b == nil {
		return conn, nil
	}
	counted := &budgetConn{Conn: conn, budget: b}
	b.mu.Lock()
	defer b.mu.Unlock()
	// exhaust ends spent before it takes the lock, so it closes each connection that is added here.
	if err := b.err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	b.open[counted] = struct{}{}
	return counted, nil
}

func (b *networkBudget) forget(conn *budgetConn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.open, conn)
}

// exhaust ends every connection. Only the first reason counts.
func (b *networkBudget) exhaust(verb string, limit int64) error {
	b.spend(&networkLimitError{verb: verb, limit: limit})
	b.mu.Lock()
	open := slices.Collect(maps.Keys(b.open))
	b.mu.Unlock()
	for _, conn := range open {
		_ = conn.Close()
	}
	if len(open) > 0 {
		log.Info().Int64("received", b.received.Load()).Int64("sent", b.sent.Load()).
			Msg("the network budget of the browsers is spent")
	}
	return b.err()
}

func (b *networkBudget) receive(n int) error {
	if total := b.received.Add(int64(n)); b.maxReceived > 0 && total > b.maxReceived {
		return b.exhaust("received", b.maxReceived)
	}
	return nil
}

func (b *networkBudget) send(n int) error {
	if total := b.sent.Add(int64(n)); b.maxSent > 0 && total > b.maxSent {
		return b.exhaust("sent", b.maxSent)
	}
	return nil
}

// budgetConn has no ReadFrom or WriteTo, which would go around the count.
type budgetConn struct {
	net.Conn

	budget *networkBudget
}

func (c *budgetConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		if spent := c.budget.receive(n); spent != nil {
			return 0, spent
		}
	}
	return n, err
}

// Write counts first: nothing over the limit leaves.
func (c *budgetConn) Write(p []byte) (int, error) {
	if err := c.budget.send(len(p)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(p)
	c.budget.sent.Add(int64(n - len(p)))
	return n, err
}

func (c *budgetConn) Close() error {
	c.budget.forget(c)
	return c.Conn.Close()
}

// CloseWrite says that nothing more will be sent. A tunnel of the browser asks for it.
func (c *budgetConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}

// overNetworkLimit writes in the report why the steps stopped, and returns their error. A last
// step that passed fails too: what it saw was cut off.
func overNetworkLimit(report *steps.Result, runErr, spent error) error {
	at := len(report.Steps) - 1
	if failed, ok := errors.AsType[*steps.StepError](runErr); ok {
		at = failed.Index
	} else if runErr != nil {
		return spent // before the first step
	}
	step := &report.Steps[at]
	report.Status, step.Status, step.Error = steps.Failed, steps.Failed, spent.Error()
	// Without the target, which can hold a secret: withoutPageText keeps this text.
	return &steps.StepError{Index: at, Verb: step.Verb, Err: spent}
}
