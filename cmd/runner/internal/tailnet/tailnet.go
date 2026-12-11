package tailnet

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog/log"
	"tailscale.com/envknob"
	"tailscale.com/ipn"
	"tailscale.com/tsnet"
)

// upTimeout bounds the join at start. A device whose key expired, or a state
// directory with no device and no auth key, waits for an interactive login
// that never comes; the runner fails instead of hanging.
const upTimeout = 2 * time.Minute

const (
	hostDialTimeout   = 30 * time.Second
	hostDialKeepAlive = 30 * time.Second
)

// ErrNotRunning is returned by Dial while the device is not connected.
var ErrNotRunning = errors.New("the runner's tailnet device is not running")

// Network is the runner's running tailnet device.
type Network struct {
	server *tsnet.Server
	state  atomic.Int64 // ipn.State
	stop   context.CancelFunc
	done   chan struct{}
}

// Join brings the runner's device up on the tailnet and waits until it runs.
func Join(ctx context.Context, config Config) (*Network, error) {
	if err := checkStateDir(config.StateDir); err != nil {
		return nil, err
	}
	// Keep the runner's network logs off log.tailscale.com.
	envknob.SetNoLogsNoSupport()

	server := &tsnet.Server{
		Dir:        config.StateDir,
		Hostname:   config.Hostname,
		AuthKey:    config.AuthKey,
		ControlURL: config.ControlURL,
		Ephemeral:  false,
		// Host-network dials (the control server, non-tailnet targets) use a
		// plain dialer, as the runner did before it joined a tailnet.
		SystemDial: (&net.Dialer{Timeout: hostDialTimeout, KeepAlive: hostDialKeepAlive}).DialContext,
		UserLogf: func(format string, args ...any) {
			log.Info().Str("component", "tailnet").Msg(strings.TrimSpace(fmt.Sprintf(format, args...)))
		},
		Logf: func(format string, args ...any) {
			log.Debug().Str("component", "tailnet").Msg(strings.TrimSpace(fmt.Sprintf(format, args...)))
		},
	}

	upCtx, cancel := context.WithTimeout(ctx, upTimeout)
	defer cancel()
	status, err := server.Up(upCtx)
	if err != nil {
		closeErr := server.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			err = fmt.Errorf(
				"the device did not reach the tailnet within %s; it needs a login: set a valid %s"+
					" (a stored device whose key expired needs a new one): %w",
				upTimeout, envAuthKey, err,
			)
		}
		return nil, errors.Join(fmt.Errorf("join tailnet: %w", err), closeErr)
	}

	localClient, err := server.LocalClient()
	if err != nil {
		return nil, errors.Join(fmt.Errorf("tailnet local client: %w", err), server.Close())
	}
	if _, prefsErr := localClient.EditPrefs(ctx, &ipn.MaskedPrefs{
		RouteAllSet: true,
		RouteAll:    config.AcceptRoutes,
	}); prefsErr != nil {
		return nil, errors.Join(fmt.Errorf("tailnet accept routes: %w", prefsErr), server.Close())
	}

	ips := make([]string, 0, len(status.TailscaleIPs))
	for _, ip := range status.TailscaleIPs {
		ips = append(ips, ip.String())
	}
	name := config.Hostname
	if status.Self != nil && status.Self.DNSName != "" {
		name = strings.TrimSuffix(status.Self.DNSName, ".")
	}
	log.Info().
		Str("component", "tailnet").
		Str("device", name).
		Strs("tailscale_ips", ips).
		Bool("accept_routes", config.AcceptRoutes).
		Msg("joined tailnet")

	watchCtx, stop := context.WithCancel(context.Background())
	network := &Network{server: server, stop: stop, done: make(chan struct{})}
	network.state.Store(int64(ipn.Running))
	go network.watch(watchCtx)
	return network, nil
}

// Dial opens a connection through the device. Tailnet devices, MagicDNS names
// and accepted subnet routes go over the tailnet; any other address goes out
// on the host network.
//
// While the device is not running (its key expired, or it was removed from the
// tailnet), every dial fails at once with ErrNotRunning: tsnet would otherwise
// hold each dial, private or not, until the step's timeout.
func (n *Network) Dial(ctx context.Context, network, addr string) (net.Conn, error) {
	if state := ipn.State(n.state.Load()); state != ipn.Running {
		return nil, fmt.Errorf("%w (state %s): dial %s", ErrNotRunning, state, addr)
	}
	return n.server.Dial(ctx, network, addr)
}

// Close takes the device offline. It stays registered: the next start reuses it.
func (n *Network) Close() error {
	n.stop()
	<-n.done
	return n.server.Close()
}

// watch tracks the device state for Dial and logs when the device leaves or
// regains the Running state. tsnet reconnects by itself after network loss;
// an expired or removed device needs the operator.
func (n *Network) watch(ctx context.Context) {
	defer close(n.done)
	localClient, err := n.server.LocalClient()
	if err != nil {
		return
	}
	watcher, err := localClient.WatchIPNBus(ctx, ipn.NotifyInitialState)
	if err != nil {
		return
	}
	defer func() { _ = watcher.Close() }()

	last := ipn.Running
	for {
		notify, nextErr := watcher.Next()
		if nextErr != nil {
			return
		}
		if notify.State == nil || *notify.State == last {
			continue
		}
		state := *notify.State
		n.state.Store(int64(state))
		if state == ipn.Running {
			log.Info().Str("component", "tailnet").Msg("tailnet connection restored")
		} else {
			log.Warn().Str("component", "tailnet").Str("state", state.String()).
				Msg("tailnet device is not running; flow steps fail until it returns")
		}
		last = state
	}
}
