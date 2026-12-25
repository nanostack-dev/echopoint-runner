package clouddial

import (
	"context"
	"net"
	"net/netip"
)

// DialFirstForTest dials addresses that hostIPs would refuse, such as loopback.
func DialFirstForTest(
	ctx context.Context, dialer *net.Dialer, network, port string, ips ...netip.Addr,
) (net.Conn, error) {
	return dialFirst(ctx, dialer, network, port, ips)
}
