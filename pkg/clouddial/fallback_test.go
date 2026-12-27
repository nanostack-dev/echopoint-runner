package clouddial_test

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/stretchr/testify/require"
)

var errDown = errors.New("address is down")

func loopbackPort(t *testing.T) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = listener.Close() })
	_, port, err := net.SplitHostPort(listener.Addr().String())
	require.NoError(t, err)
	return port
}

func TestDialTriesTheNextAddressWhenOneFails(t *testing.T) {
	port := loopbackPort(t)
	refused := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		if strings.HasPrefix(address, "192.0.2.1:") {
			return errDown
		}
		return nil
	}}

	conn, err := clouddial.DialFirstForTest(t.Context(), refused, "tcp", port,
		netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("127.0.0.1"))

	require.NoError(t, err)
	require.Equal(t, net.JoinHostPort("127.0.0.1", port), conn.RemoteAddr().String())
	require.NoError(t, conn.Close())
}

func TestDialKeepsTimeForTheNextAddressWhenOneIsSilent(t *testing.T) {
	port := loopbackPort(t)
	silent := &net.Dialer{Timeout: 2 * time.Second}
	silent.ControlContext = func(ctx context.Context, _, address string, _ syscall.RawConn) error {
		if strings.HasPrefix(address, "192.0.2.1:") {
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}

	conn, err := clouddial.DialFirstForTest(t.Context(), silent, "tcp", port,
		netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("127.0.0.1"))

	require.NoError(t, err)
	require.NoError(t, conn.Close())
}

func TestDialReturnsTheFirstErrorWhenEveryAddressFails(t *testing.T) {
	tried := 0
	down := &net.Dialer{Timeout: 5 * time.Second, Control: func(string, string, syscall.RawConn) error {
		tried++
		return errDown
	}}

	_, err := clouddial.DialFirstForTest(t.Context(), down, "tcp4", "443",
		netip.MustParseAddr("2001:db8::1"), netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2"))

	require.ErrorIs(t, err, errDown)
	require.ErrorContains(t, err, "192.0.2.1")
	require.Equal(t, 2, tried, "tcp4 skips the IPv6 address")
}
