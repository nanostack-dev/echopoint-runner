package node

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nanostack-dev/saltimbanque"
	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Networks that pages may reach (ECHOPOINT_BROWSER_NETWORK).
const (
	// BrowserNetworkPrivate allows private and loopback addresses, as request
	// nodes do on a self-hosted runner.
	BrowserNetworkPrivate = "private"
	// BrowserNetworkPublic allows only addresses of the public internet.
	BrowserNetworkPublic = "public"
)

const (
	// browserStartTimeout is for Chromium, and then once more for the page of the steps.
	browserStartTimeout = 30 * time.Second
	browserDialTimeout  = 30 * time.Second
	// browserEndGrace is for what follows the timeout of the steps: a picture of the failure, the
	// title and the session, each with a limit of its own.
	browserEndGrace = 30 * time.Second
	// browserCloseTimeout is longer than all limits of Close together.
	browserCloseTimeout = time.Minute
)

// BrowserOptions configures the browsers of a runner.
type BrowserOptions struct {
	// Executable is the Chromium to start. Empty takes the one saltimbanque finds.
	Executable string
	// MaxConcurrent bounds the browsers that run at once in this process.
	MaxConcurrent int
	// Network is BrowserNetworkPrivate or BrowserNetworkPublic.
	Network string
	// Sandbox turns on Chromium's own sandbox. Few containers allow it.
	Sandbox bool
	// SkipStartCheck saves the start of a browser that only shows that it works. It is for a
	// process that runs one job, which starts the same browser right after. Version is empty until then.
	SkipStartCheck bool
	// MaxReceivedBytes and MaxSentBytes limit all connections of all browsers of the host together,
	// for its whole life. 0 is no limit. Past one, every connection closes, no new one opens, and
	// the steps fail with BROWSER_NETWORK_LIMIT.
	MaxReceivedBytes, MaxSentBytes int64
}

// BrowserHost starts the browsers of browser nodes. The runner shares one, so
// that MaxConcurrent holds across all its flows.
type BrowserHost struct {
	options BrowserOptions
	slots   chan struct{}
	version atomic.Pointer[string]
	network *networkBudget
	// maxVideoBytes is maxBrowserVideoBytes, except in a test.
	maxVideoBytes int64
	// startTimeout and endGrace are browserStartTimeout and browserEndGrace, except in a test.
	startTimeout, endGrace time.Duration
	// connect is nil, except in a test: then it takes the place of dialChecked.
	connect netdial.DialFunc
}

// NewBrowserHost starts a browser once and closes it, unless SkipStartCheck is set. A
// runner that cannot run one must not declare that it can: every job routed to it would fail.
func NewBrowserHost(ctx context.Context, options BrowserOptions) (*BrowserHost, error) {
	if options.Network != BrowserNetworkPrivate && options.Network != BrowserNetworkPublic {
		return nil, fmt.Errorf("browser network %q is neither private nor public", options.Network)
	}
	if options.MaxReceivedBytes < 0 || options.MaxSentBytes < 0 {
		return nil, errors.New("a network limit of the browser is negative")
	}
	host := &BrowserHost{
		options:       options,
		slots:         make(chan struct{}, max(options.MaxConcurrent, 1)),
		network:       newNetworkBudget(options.MaxReceivedBytes, options.MaxSentBytes),
		maxVideoBytes: maxBrowserVideoBytes,
		startTimeout:  browserStartTimeout,
		endGrace:      browserEndGrace,
	}
	if options.SkipStartCheck {
		return host, nil
	}
	browser, err := host.launch(ctx)
	if err != nil {
		return nil, fmt.Errorf("start the browser: %w", err)
	}
	if err = browser.Close(); err != nil {
		return nil, fmt.Errorf("close the browser: %w", err)
	}
	return host, nil
}

// Version is the version of the browser that started last, such as 161.0.8219.4. It is empty
// before the first one.
func (h *BrowserHost) Version() string {
	if version := h.version.Load(); version != nil {
		return *version
	}
	return ""
}

// acquire waits for a free slot. The caller calls release at the end.
func (h *BrowserHost) acquire(ctx context.Context) (func(), error) {
	select {
	case h.slots <- struct{}{}:
		return func() { <-h.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// launch starts one browser. saltimbanque gives it a fresh profile and an
// environment without the runner's variables, which hold its API key.
func (h *BrowserHost) launch(ctx context.Context) (*saltimbanque.Browser, error) {
	ctx, cancel := context.WithTimeout(ctx, h.startTimeout)
	defer cancel()
	options := []saltimbanque.LaunchOption{saltimbanque.Dialer(h.dial)}
	if h.options.Executable != "" {
		options = append(options, saltimbanque.Executable(h.options.Executable))
	}
	if h.options.Sandbox {
		options = append(options, saltimbanque.WithChromium(saltimbanque.ChromiumOptions{Sandbox: true}))
	}
	browser, err := saltimbanque.Launch(ctx, options...)
	if err != nil {
		return nil, err
	}
	version := browser.Version()
	h.version.Store(&version)
	return browser, nil
}

// newPage opens the page of the steps.
func (h *BrowserHost) newPage(
	ctx context.Context, browser *saltimbanque.Browser, options []saltimbanque.ContextOption,
) (*saltimbanque.Page, error) {
	// Without a limit here, saltimbanque would wait for as long as the run may take.
	ctx, cancel := context.WithTimeout(ctx, h.startTimeout)
	defer cancel()
	return browser.NewPage(ctx, options...)
}

// publicOnly reports whether no page can open a private address.
func (h *BrowserHost) publicOnly() bool {
	return h != nil && h.options.Network == BrowserNetworkPublic
}

// close ends a browser. saltimbanque kills one that does not end by itself. The step does
// not wait for more than browserCloseTimeout, whatever happens.
func (h *BrowserHost) close(nodeID string, browser io.Closer) {
	closed := make(chan error, 1)
	go func() { closed <- browser.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			log.Warn().Err(err).Str("nodeID", nodeID).Msg("browser did not close cleanly")
		}
	case <-time.After(browserCloseTimeout):
		log.Error().Str("nodeID", nodeID).Msg("browser did not close; the step goes on without it")
	}
}

// endAfter closes the browser when its steps are not over after limit and a grace, unless the
// function that it returns is called before. The steps have limits of their own, so this is for a
// browser that does not keep to them.
func (h *BrowserHost) endAfter(limit time.Duration, nodeID string, browser io.Closer) func() {
	timer := time.AfterFunc(limit+h.endGrace, func() {
		log.Warn().Str("nodeID", nodeID).Msg("the browser is still busy long after its time was over; closing it")
		_ = browser.Close() // the step reports the error of its own close, which is the same
	})
	return func() { timer.Stop() }
}

// dial opens every connection of the browser: pages, redirects, iframes,
// scripts and WebSockets. It checks the address after name resolution, so a
// public name that leads to a refused address is refused too.
func (h *BrowserHost) dial(ctx context.Context, network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, browserDialTimeout)
	defer cancel()
	ctx, _, stop := h.network.within(ctx)
	defer stop()
	connect := h.connect
	if connect == nil {
		connect = h.dialChecked
	}
	conn, err := connect(ctx, network, addr)
	if err == nil {
		conn, err = h.network.watch(conn)
	}
	if err = h.network.instead(err); err != nil {
		log.Debug().Err(err).Str("addr", addr).Msg("browser connection refused or failed")
		return nil, err
	}
	log.Debug().Str("addr", addr).Str("remote_ip", conn.RemoteAddr().String()).Msg("browser connection")
	return conn, nil
}

func (h *BrowserHost) dialChecked(ctx context.Context, network, addr string) (net.Conn, error) {
	// A tailnet is a private network: the public policy never uses its dialer.
	if tailnet := netdial.Get(); tailnet != nil && h.options.Network == BrowserNetworkPrivate {
		return h.dialTailnet(ctx, tailnet, network, addr)
	}
	dialer := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		to, err := netip.ParseAddrPort(address)
		if err != nil {
			return err
		}
		return h.checkAddress(to.Addr())
	}}
	return dialer.DialContext(ctx, network, addr)
}

// dialTailnet dials through the runner's tailnet, which resolves names itself. An
// address in addr is checked before the dial, a resolved one right after it,
// before any byte is sent.
func (h *BrowserHost) dialTailnet(
	ctx context.Context, dial netdial.DialFunc, network, addr string,
) (net.Conn, error) {
	if to, err := netip.ParseAddrPort(addr); err == nil {
		if err = h.checkAddress(to.Addr()); err != nil {
			return nil, err
		}
	}
	conn, err := dial(ctx, network, addr)
	if err != nil {
		return nil, err
	}
	if to, parseErr := netip.ParseAddrPort(conn.RemoteAddr().String()); parseErr == nil {
		if err = h.checkAddress(to.Addr()); err != nil {
			_ = conn.Close()
			return nil, err
		}
	}
	return conn, nil
}

// metadataAddresses are the metadata services of cloud hosts that are not
// link-local: AWS over IPv6 and Alibaba Cloud.
//
//nolint:gochecknoglobals // immutable lookup table
var metadataAddresses = []netip.Addr{netip.MustParseAddr("fd00:ec2::254"), netip.MustParseAddr("100.100.100.200")}

// nat64 is the prefix under which an IPv6-only network reaches IPv4 addresses.
//
//nolint:gochecknoglobals // immutable
var nat64 = netip.MustParsePrefix("64:ff9b::/96")

// checkAddress refuses addresses that no page may reach. The metadata service of
// a cloud host answers with credentials.
func (h *BrowserHost) checkAddress(ip netip.Addr) error {
	ip = ip.Unmap()
	reached := ip
	if nat64.Contains(ip) {
		wide := ip.As16()
		reached = netip.AddrFrom4([4]byte(wide[12:]))
	}
	switch {
	case reached.IsLinkLocalUnicast(), slices.Contains(metadataAddresses, reached):
		return fmt.Errorf("%w: %s is a link-local or metadata address", saltimbanque.ErrBlocked, ip)
	case reached.IsMulticast(), reached.IsUnspecified():
		return fmt.Errorf("%w: %s is not the address of a host", saltimbanque.ErrBlocked, ip)
	case h.publicOnly() && clouddial.Local(reached) && clouddial.Job():
		return fmt.Errorf("%w: %s is not a public address, and Echopoint Cloud opens only public ones; "+
			"a self-hosted runner can open it", saltimbanque.ErrBlocked, ip)
	case h.publicOnly() && clouddial.Local(reached):
		return fmt.Errorf("%w: %s is not a public address, and this runner opens only public ones "+
			"(ECHOPOINT_BROWSER_NETWORK)", saltimbanque.ErrBlocked, ip)
	}
	return nil
}

// browserError turns an error of saltimbanque into the error of a step. A refused
// address has its own code: the operator, not the page, must change something.
func browserError(ctx context.Context, err error, fallback string) *spi.UserError {
	code := fallback
	switch {
	case ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled):
		code = browserCancelledCode
	case isNetworkLimit(err):
		code = browserNetworkLimitCode
	case errors.Is(err, steps.ErrTimeout):
		code = browserTimeoutCode
	case errors.Is(err, saltimbanque.ErrBlocked):
		code = browserAddressRefusedCode
	case errors.Is(err, saltimbanque.ErrCrashed):
		code = browserCrashedCode
	}
	return spi.NewUserError(code, redact.HideCut(ctx, err.Error()), nil)
}
