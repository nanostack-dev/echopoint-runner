// Package tailnet joins the self-hosted runner to a Tailscale tailnet so flow
// steps reach private hosts: tailnet devices, MagicDNS names and subnet routes.
//
// The runner registers once, as a persistent (non-ephemeral) device, and keeps
// its identity in a state directory. Every later start reuses that device, so
// restarts and redeploys do not register new devices against the tailnet's
// quota. The auth key is needed only for the first registration.
package tailnet

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	envAuthKey      = "ECHOPOINT_TAILSCALE_AUTH_KEY"
	envStateDir     = "ECHOPOINT_TAILSCALE_STATE_DIR"
	envHostname     = "ECHOPOINT_TAILSCALE_HOSTNAME"
	envControlURL   = "ECHOPOINT_TAILSCALE_CONTROL_URL"
	envAcceptRoutes = "ECHOPOINT_TAILSCALE_ACCEPT_ROUTES"

	defaultHostname = "echopoint-runner"
)

// Config is the runner's tailnet configuration.
type Config struct {
	// AuthKey registers the device the first time. Ignored once StateDir holds
	// a registered device.
	AuthKey string
	// StateDir keeps the device identity across restarts. Required.
	StateDir string
	// Hostname is the device name shown in the tailnet.
	Hostname string
	// ControlURL is the coordination server; empty uses Tailscale's.
	ControlURL string
	// AcceptRoutes uses subnet routes that other devices advertise.
	AcceptRoutes bool
}

// LoadConfig reads the tailnet configuration from the environment. It returns
// ok=false when neither ECHOPOINT_TAILSCALE_STATE_DIR nor
// ECHOPOINT_TAILSCALE_AUTH_KEY is set: the runner then joins no tailnet.
func LoadConfig(getenv func(string) string) (Config, bool, error) {
	config := Config{
		AuthKey:      strings.TrimSpace(getenv(envAuthKey)),
		StateDir:     strings.TrimSpace(getenv(envStateDir)),
		Hostname:     strings.TrimSpace(getenv(envHostname)),
		ControlURL:   strings.TrimSpace(getenv(envControlURL)),
		AcceptRoutes: true,
	}
	if config.AuthKey == "" && config.StateDir == "" {
		return Config{}, false, nil
	}
	if config.StateDir == "" {
		// Without a state directory every start would register a new device.
		return Config{}, false, fmt.Errorf(
			"%s is required with %s: without it every restart registers a new device", envStateDir, envAuthKey,
		)
	}
	if config.Hostname == "" {
		config.Hostname = defaultHostname
	}
	if raw := strings.TrimSpace(getenv(envAcceptRoutes)); raw != "" {
		accept, err := strconv.ParseBool(raw)
		if err != nil {
			return Config{}, false, fmt.Errorf("%s must be true or false: %w", envAcceptRoutes, err)
		}
		config.AcceptRoutes = accept
	}
	return config, true, nil
}

// checkStateDir creates the state directory and proves the runner can write
// to it, so a read-only or missing volume fails at start, not after a
// registration that cannot be saved.
func checkStateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s %s: %w", envStateDir, dir, err)
	}
	probe, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return fmt.Errorf("%s %s is not writable: %w", envStateDir, dir, err)
	}
	name := probe.Name()
	return errors.Join(probe.Close(), os.Remove(name))
}
