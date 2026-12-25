package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/nanostack-dev/echopoint-runner/cmd/runner/internal/tailnet"
	"github.com/nanostack-dev/echopoint-runner/internal/config"
	internalLogger "github.com/nanostack-dev/echopoint-runner/internal/logger"
	runnerruntime "github.com/nanostack-dev/echopoint-runner/internal/runtime"
	"github.com/nanostack-dev/echopoint-runner/pkg/ephemeral"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/rs/zerolog/log"
	"github.com/spf13/cobra"
)

func main() {
	if err := newRootCommand().Execute(); err != nil {
		os.Exit(exitCode(err))
	}
}

// errServeFailed marks a long-lived (serve) runner failure. It exits 1 to preserve the
// pre-cobra long-lived runner behaviour; the underlying error is logged before returning.
var errServeFailed = errors.New("serve failed")

// exitCode maps known sentinel errors to stable exit codes:
//
//   - ErrFlowFailed  → 1  (ephemeral flow ran but produced a failed result)
//   - errServeFailed → 1  (long-lived runner exited with an error; preserves prior behaviour)
//   - anything else  → 3  (API/runner/contract/infra error)
func exitCode(err error) int {
	if errors.Is(err, ephemeral.ErrFlowFailed) || errors.Is(err, errServeFailed) {
		return 1
	}
	return 3 //nolint:mnd // 3 = API/runner/contract error per CLI contract
}

func newRootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:           "echopoint-runner",
		Short:         "Echopoint flow execution runtime",
		SilenceErrors: true,
		SilenceUsage:  true,
		// Backward compatibility: existing deployments (Dockerfile ENTRYPOINT, infra)
		// invoke the binary with no subcommand and expect the long-lived self-hosted
		// runner. Default the root command to that behaviour so "echopoint-runner" keeps
		// working exactly as before, while still allowing explicit "serve"/"ephemeral".
		Args: cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runLongLivedRunner()
		},
	}

	root.AddCommand(newServeCommand())
	root.AddCommand(ephemeral.NewCommand())

	return root
}

// newServeCommand wraps the existing long-lived runner logic as a cobra command so that
// "echopoint-runner serve" is an explicit alias for the default no-subcommand behaviour.
func newServeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "serve",
		Short: "Run the long-lived self-hosted runner (claims queued jobs)",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return runLongLivedRunner()
		},
	}
}

func runLongLivedRunner() error {
	configValue, err := config.Load()
	if err != nil {
		// Logger not yet initialised from config; the default logger writes to stderr.
		log.Error().Err(err).Msg("failed to load runner config")
		return errServeFailed
	}

	internalLogger.InitLogger(configValue.LogLevel, internalLogger.Format(configValue.LogFormat))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	network, err := joinTailnet(ctx)
	if err != nil {
		log.Error().Err(err).Msg("failed to join tailnet")
		return errServeFailed
	}
	if network != nil {
		netdial.Set(network.Dial)
		defer func() {
			netdial.Set(nil)
			if closeErr := network.Close(); closeErr != nil {
				log.Warn().Err(closeErr).Msg("tailnet close failed")
			}
		}()
	}

	browsers, err := startBrowsers(ctx, configValue)
	if err != nil {
		log.Error().Err(err).Msg("browser nodes are enabled, but the browser does not work")
		return errServeFailed
	}

	runtime := runnerruntime.New(configValue, browsers)
	log.Info().
		Str("runner_id", configValue.RunnerID).
		Str("boot_id", runtime.BootID().String()).
		Str("base_url", configValue.BaseURL).
		Str("organization_id", configValue.OrganizationID).
		Msg("runner booted")

	runErr := runtime.Run(ctx)
	if runErr != nil && !errors.Is(runErr, context.Canceled) {
		// Log the underlying error and exit 1, matching the pre-cobra long-lived behaviour.
		log.Error().Err(runErr).Msg("runner exited with error")
		return errServeFailed
	}

	log.Info().Msg("runner stopped")
	return nil
}

// startBrowsers checks that Chromium starts, before the runner declares that it
// runs browser nodes. It returns nil when the operator did not enable them.
func startBrowsers(ctx context.Context, configValue config.Config) (*node.BrowserHost, error) {
	if !configValue.BrowserEnabled {
		return nil, nil //nolint:nilnil // no browsers is the default, not an error
	}
	host, err := node.NewBrowserHost(ctx, node.BrowserOptions{
		Executable:    configValue.BrowserPath,
		MaxConcurrent: configValue.BrowserMaxConcurrent,
		Network:       configValue.BrowserNetwork,
		Sandbox:       configValue.BrowserSandbox,
	})
	if err != nil {
		return nil, err
	}
	log.Info().Str("browser", host.Version()).Str("network", configValue.BrowserNetwork).
		Int("max_concurrent", configValue.BrowserMaxConcurrent).Msg("browser nodes enabled")
	return host, nil
}

// joinTailnet joins the Tailscale tailnet the ECHOPOINT_TAILSCALE_* variables
// configure, before the runner claims work. It returns nil when none is set.
func joinTailnet(ctx context.Context) (*tailnet.Network, error) {
	tailnetConfig, enabled, err := tailnet.LoadConfig(os.Getenv)
	if err != nil || !enabled {
		return nil, err
	}
	return tailnet.Join(ctx, tailnetConfig)
}
