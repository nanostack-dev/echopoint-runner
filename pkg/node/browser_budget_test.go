package node //nolint:testpackage // the budget has no exported form

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// budgetHost has a budget, and reaches the servers of a test.
func budgetHost(t *testing.T, received, sent int64) *BrowserHost {
	t.Helper()
	host, err := NewBrowserHost(t.Context(), BrowserOptions{
		Network: BrowserNetworkPrivate, SkipStartCheck: true, MaxReceivedBytes: received, MaxSentBytes: sent,
	})
	require.NoError(t, err)
	return host
}

// tcpServer runs serve for each connection.
func tcpServer(t *testing.T, serve func(net.Conn)) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() { defer conn.Close(); serve(conn) }()
		}
	}()
	return listener.Addr().String()
}

func TestNetworkBudget_ReceivedOverTheLimitEndsEveryConnection(t *testing.T) {
	host := budgetHost(t, 1000, 0)
	silent := tcpServer(t, func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) })
	talks := tcpServer(t, func(conn net.Conn) {
		_, _ = conn.Write(make([]byte, 600))
		_, _ = io.Copy(io.Discard, conn)
	})

	idle, err := host.dial(t.Context(), "tcp", silent)
	require.NoError(t, err)
	idleEnd := make(chan error, 1)
	go func() { _, readErr := idle.Read(make([]byte, 1)); idleEnd <- readErr }()

	first, err := host.dial(t.Context(), "tcp", talks)
	require.NoError(t, err)
	_, err = io.ReadFull(first, make([]byte, 600))
	require.NoError(t, err, "600 of 1000 bytes")
	require.NoError(t, host.network.err())

	second, err := host.dial(t.Context(), "tcp", talks)
	require.NoError(t, err)
	n, err := io.ReadFull(second, make([]byte, 600))
	require.ErrorContains(t, err, "received more than 1000 bytes")
	assert.LessOrEqual(t, n, 400, "nothing over the limit reaches the page")

	select {
	case readErr := <-idleEnd:
		require.Error(t, readErr)
	case <-time.After(5 * time.Second):
		t.Fatal("a connection that waits stayed open")
	}
	_, err = host.dial(t.Context(), "tcp", talks)
	assert.True(t, isNetworkLimit(err), "a new connection: %v", err)
	assert.Empty(t, host.network.open)
}

func TestNetworkBudget_SendsNothingOverTheLimit(t *testing.T) {
	host := budgetHost(t, 0, 1<<20)
	got := make(chan int64, 1)
	sink := tcpServer(t, func(conn net.Conn) { n, _ := io.Copy(io.Discard, conn); got <- n })
	conn, err := host.dial(t.Context(), "tcp", sink)
	require.NoError(t, err)
	_, err = conn.Write(make([]byte, 1<<20))
	require.NoError(t, err)
	_, err = conn.Write([]byte("x"))
	require.ErrorContains(t, err, "sent more than 1 MiB")
	assert.Equal(t, int64(1<<20), <-got)
}

// A server that takes its time to accept does not outlive the budget either.
func TestNetworkBudget_EndsADialOnItsWay(t *testing.T) {
	host := budgetHost(t, 1, 0)
	started := make(chan struct{})
	host.connect = func(ctx context.Context, _, _ string) (net.Conn, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}
	failed := make(chan error, 1)
	go func() { _, err := host.dial(t.Context(), "tcp", "slow.example:80"); failed <- err }()
	<-started
	_ = host.network.receive(2)
	select {
	case err := <-failed:
		assert.True(t, isNetworkLimit(err), "%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the dial went on")
	}
}

// A connection that opens in the moment in which the budget ends is closed too.
func TestNetworkBudget_LeavesNoConnectionOpen(t *testing.T) {
	for range 200 {
		budget := newNetworkBudget(10, 0)
		var all sync.WaitGroup
		for i := range 8 {
			all.Go(func() {
				ours, theirs := net.Pipe()
				defer theirs.Close()
				conn, err := budget.watch(ours)
				if err != nil {
					assert.True(t, isNetworkLimit(err))
					return
				}
				if i%2 == 0 { // the others are silent, so only the end of the budget closes them
					go func() { _, _ = theirs.Write(make([]byte, 4)) }()
				}
				_, err = io.Copy(io.Discard, conn) // ends only when somebody closes it
				assert.Error(t, err)
			})
		}
		ended := make(chan struct{})
		go func() { all.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(10 * time.Second):
			t.Fatal("a connection stayed open")
		}
		assert.Empty(t, budget.open)
	}
}

func TestNetworkBudget_KeepsTheHalfCloseOfATunnel(t *testing.T) {
	host := budgetHost(t, 100, 100)
	echo := tcpServer(t, func(conn net.Conn) { text, _ := io.ReadAll(conn); _, _ = conn.Write(text) })
	conn, err := host.dial(t.Context(), "tcp", echo)
	require.NoError(t, err)
	_, err = conn.Write([]byte("hello"))
	require.NoError(t, err)
	half, ok := conn.(interface{ CloseWrite() error })
	require.True(t, ok)
	require.NoError(t, half.CloseWrite())
	text, err := io.ReadAll(conn)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(text))
	require.NoError(t, conn.Close())
	assert.Empty(t, host.network.open)
}

func TestNetworkBudget_NoLimitChangesNothing(t *testing.T) {
	host := budgetHost(t, 0, 0)
	assert.Nil(t, host.network)
	conn, err := host.dial(t.Context(), "tcp", tcpServer(t, func(net.Conn) {}))
	require.NoError(t, err)
	assert.IsType(t, &net.TCPConn{}, conn)

	_, err = NewBrowserHost(t.Context(), BrowserOptions{Network: BrowserNetworkPublic, MaxSentBytes: -1})
	require.ErrorContains(t, err, "negative")
}

func TestOverNetworkLimit(t *testing.T) {
	spent := &networkLimitError{verb: "received", limit: 500 << 20}
	report := func() *steps.Result {
		return &steps.Result{Status: steps.Passed, Steps: []steps.StepResult{
			{Verb: "goto", Status: steps.Passed}, {Verb: "click", Target: `text "secret"`, Status: steps.Passed},
		}}
	}
	t.Run("the step that ran gets the cause", func(t *testing.T) {
		result := report()
		stopped := &steps.StepError{Index: 0, Verb: "goto", Err: errors.New("the run was cancelled")}
		err := overNetworkLimit(result, stopped, spent)
		require.EqualError(t, err, "step 1 (goto): the pages received more than 500 MiB, "+
			"the network limit of all browser steps of this run together")
		assert.Equal(t, spent.Error(), result.Steps[0].Error)
	})
	t.Run("a last step that passed fails", func(t *testing.T) {
		result := report()
		err := overNetworkLimit(result, nil, spent)
		assert.Equal(t, steps.Failed, result.Status)
		assert.Equal(t, steps.Failed, result.Steps[1].Status)
		assert.NotContains(t, err.Error(), "secret")
		failure := withoutPageText(runFailure(t.Context(), err), err)
		assert.Equal(t, browserNetworkLimitCode, failure.Code)
		assert.Contains(t, failure.Error(), "500 MiB", "this reason shows nothing of the page")
	})
	t.Run("before the first step", func(t *testing.T) {
		assert.Equal(t, spent, overNetworkLimit(report(), context.Canceled, spent))
	})
}
