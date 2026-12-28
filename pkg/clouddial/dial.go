// Package clouddial blocks Cloud job HTTP from local address ranges.
package clouddial

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sync"
	"time"
)

const (
	cloudJobIDEnv = "CLOUD_JOB_ID"
	dialTimeout   = 30 * time.Second
	dialKeepAlive = 30 * time.Second
)

// ErrLocalAddress is returned when a Cloud job dials a local address range.
var ErrLocalAddress = errors.New("cloud job refused a local address")

// Job reports whether this process is a Cloud job.
// The Cloud worker sets CLOUD_JOB_ID before it runs the flow. No extra setting is required.
func Job() bool {
	return os.Getenv(cloudJobIDEnv) != ""
}

// Client is the HTTP client for a Cloud job.
// It refuses every reserved address block, and it returns a redirect response
// without dialing the next address. A caller that sets another CheckRedirect
// dials every hop through the same check.
//
// 10.1.2.3 is refused. 1.1.1.1 is allowed. A 302 from 1.1.1.1 is the result
// the flow sees. The Location target is not dialed.
//
// Each call returns a new client, which the caller may change. They share one
// connection pool: a kept connection goes to an address that was checked when
// it was dialed.
func Client() *http.Client {
	return &http.Client{
		Transport: sharedTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// The Cloud worker runs each job in its own process, so no two jobs share it.
//
//nolint:gochecknoglobals // a connection pool only helps when it outlives one request
var sharedTransport = sync.OnceValue(newTransport)

func newTransport() *http.Transport {
	dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: dialKeepAlive}
	transport := cloneDefaultTransport()
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return dialChecked(ctx, dialer, network, addr)
	}
	return transport
}

// reservedNets is the IANA special-purpose list:
// https://en.wikipedia.org/wiki/Reserved_IP_addresses
//
//nolint:gochecknoglobals // the table is read on every dial and must not be rebuilt
var reservedNets = []netip.Prefix{
	netip.MustParsePrefix("224.0.0.0/4"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("10.0.0.0/8"),
	netip.MustParsePrefix("127.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("172.16.0.0/12"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("169.254.0.0/16"),
	netip.MustParsePrefix("192.168.0.0/16"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("fc00::/7"),
	netip.MustParsePrefix("ff00::/8"),
	netip.MustParsePrefix("fe80::/10"),
	netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("5f00::/16"),
	netip.MustParsePrefix("3fff::/20"),
	netip.MustParsePrefix("2001:20::/28"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("::/128"),
	netip.MustParsePrefix("::1/128"),
}

// Local reports whether ip is in a reserved address block.
//
// 10.1.2.3 and 203.0.113.5 are reserved. 1.1.1.1 is not.
// ::ffff:10.1.2.3 is reserved. ::ffff:1.1.1.1 is not.
func Local(ip netip.Addr) bool {
	if !ip.IsValid() {
		return true
	}
	// A prefix contains no zoned address, so fe80::1%en0 is checked without its zone.
	ip = ip.Unmap().WithZone("")
	return slices.ContainsFunc(reservedNets, func(reserved netip.Prefix) bool { return reserved.Contains(ip) })
}

func dialChecked(ctx context.Context, dialer *net.Dialer, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("cloud dial address: %w", err)
	}
	ips, err := hostIPs(ctx, host)
	if err != nil {
		return nil, err
	}
	return dialFirst(ctx, dialer, network, port, ips)
}

// dialFirst connects to the first of the checked addresses that answers. Like
// net.Dialer, it gives each address an equal share of the time left and
// returns the first error when none answers.
func dialFirst(
	ctx context.Context, dialer *net.Dialer, network, port string, ips []netip.Addr,
) (net.Conn, error) {
	ips = ofFamily(network, ips)
	if len(ips) == 0 {
		return nil, fmt.Errorf("cloud dial found no %s address", network)
	}
	deadline := time.Now().Add(dialer.Timeout)
	attempt := *dialer
	var firstErr error
	for i, ip := range ips {
		attempt.Timeout = time.Until(deadline) / time.Duration(len(ips)-i)
		conn, err := attempt.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		if firstErr == nil {
			firstErr = err
		}
		if ctx.Err() != nil {
			break
		}
	}
	return nil, firstErr
}

func hostIPs(ctx context.Context, host string) ([]netip.Addr, error) {
	if host == "" {
		return nil, fmt.Errorf("%w: empty host", ErrLocalAddress)
	}
	ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("cloud dial lookup %s: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("cloud dial lookup %s: no addresses", host)
	}
	if slices.ContainsFunc(ips, Local) {
		return nil, fmt.Errorf("%w: %s", ErrLocalAddress, host)
	}
	return ips, nil
}

// ofFamily returns the addresses network can dial: tcp4 and tcp6 take one family.
func ofFamily(network string, ips []netip.Addr) []netip.Addr {
	var kept []netip.Addr
	for _, ip := range ips {
		ip = ip.Unmap()
		if (network == "tcp4" && !ip.Is4()) || (network == "tcp6" && !ip.Is6()) {
			continue
		}
		kept = append(kept, ip)
	}
	return kept
}

func cloneDefaultTransport() *http.Transport {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return &http.Transport{}
	}
	return base.Clone()
}
