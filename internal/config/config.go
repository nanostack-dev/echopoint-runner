package config

import (
	"bufio"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

const (
	defaultBaseURL             = "https://apidev.echopoint.dev"
	defaultMaxParallelFlows    = 1
	defaultHeartbeatInterval   = 10 * time.Second
	defaultRequestTimeout      = 45 * time.Second
	defaultIdleBackoff         = 1 * time.Second
	defaultErrorBackoff        = 3 * time.Second
	defaultShutdownGracePeriod = 45 * time.Second
	defaultLogLevel            = "info"
	defaultLogFormat           = "json"
	defaultDotEnvPath          = ".env"
	defaultMaxResponseBytes    = 10 << 20
	// A heavy page needs about 1 GB, so two is a careful start.
	defaultBrowserMaxConcurrent = 2
)

// DefaultMaxBufferedResponseBytes bounds the response bodies one runner process
// holds in memory at once when ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES is unset.
const DefaultMaxBufferedResponseBytes = 128 << 20

type Config struct {
	BaseURL             string
	OrganizationID      string
	RunnerAPIKey        string
	RunnerID            string
	MaxParallelFlows    int
	MsBetweenRequests   int
	HeartbeatInterval   time.Duration
	RequestTimeout      time.Duration
	IdleBackoff         time.Duration
	ErrorBackoff        time.Duration
	ShutdownGracePeriod time.Duration
	LogLevel            zerolog.Level
	LogFormat           string
	MaxResponseBytes    int64
	// Labels route jobs to this runner: a claim takes only jobs whose flow
	// labels it has all of. None declares the control plane's `default`.
	Labels []string
	// MaxBufferedResponseBytes bounds the response bodies every flow of the
	// runner holds in memory at once; zero sets no bound.
	MaxBufferedResponseBytes int64
	// BashEnabled lets this runner run `bash` nodes and declare the bash_node
	// capability. The operator sets it; it is off by default.
	BashEnabled bool
	// BrowserEnabled lets this runner run `browser` nodes and declare the
	// browser_node capability. The operator sets it; it is off by default.
	BrowserEnabled bool
	// BrowserPath is the Chromium to start; empty looks for an installed one.
	BrowserPath string
	// BrowserMaxConcurrent bounds the browsers that run at once.
	BrowserMaxConcurrent int
	// BrowserNetwork says which addresses pages may reach.
	BrowserNetwork string
	// BrowserSandbox turns on Chromium's own sandbox, which few containers allow.
	BrowserSandbox bool
}

func Load() (Config, error) {
	if err := loadDotEnv(defaultDotEnvPath); err != nil {
		return Config{}, err
	}

	logLevel, err := parseLogLevel(getEnvOrDefault("ECHOPOINT_LOG_LEVEL", defaultLogLevel))
	if err != nil {
		return Config{}, err
	}

	maxParallelFlows, err := getIntEnv("ECHOPOINT_MAX_PARALLEL_FLOWS", defaultMaxParallelFlows)
	if err != nil {
		return Config{}, err
	}

	msBetweenRequests, err := getMsBetweenRequests()
	if err != nil {
		return Config{}, err
	}

	heartbeatInterval, err := getDurationEnv("ECHOPOINT_HEARTBEAT_INTERVAL", defaultHeartbeatInterval)
	if err != nil {
		return Config{}, err
	}

	requestTimeout, err := getDurationEnv("ECHOPOINT_REQUEST_TIMEOUT", defaultRequestTimeout)
	if err != nil {
		return Config{}, err
	}

	idleBackoff, err := getDurationEnv("ECHOPOINT_IDLE_BACKOFF", defaultIdleBackoff)
	if err != nil {
		return Config{}, err
	}

	errorBackoff, err := getDurationEnv("ECHOPOINT_ERROR_BACKOFF", defaultErrorBackoff)
	if err != nil {
		return Config{}, err
	}

	shutdownGracePeriod, err := getDurationEnv(
		"ECHOPOINT_SHUTDOWN_GRACE_PERIOD",
		defaultShutdownGracePeriod,
	)
	if err != nil {
		return Config{}, err
	}

	maxResponseBytes, err := MaxResponseBytes()
	if err != nil {
		return Config{}, err
	}

	maxBufferedResponseBytes, err := MaxBufferedResponseBytes()
	if err != nil {
		return Config{}, err
	}

	labels, err := RunnerLabels()
	if err != nil {
		return Config{}, err
	}

	bashEnabled, err := getBoolEnv("ECHOPOINT_BASH_ENABLED", false)
	if err != nil {
		return Config{}, err
	}

	config := Config{
		BaseURL:             strings.TrimRight(getEnvOrDefault("ECHOPOINT_BASE_URL", defaultBaseURL), "/"),
		OrganizationID:      strings.TrimSpace(os.Getenv("ECHOPOINT_ORGANIZATION_ID")),
		RunnerAPIKey:        strings.TrimSpace(os.Getenv("ECHOPOINT_RUNNER_API_KEY")),
		RunnerID:            strings.TrimSpace(os.Getenv("ECHOPOINT_RUNNER_ID")),
		MaxParallelFlows:    maxParallelFlows,
		MsBetweenRequests:   msBetweenRequests,
		HeartbeatInterval:   heartbeatInterval,
		RequestTimeout:      requestTimeout,
		IdleBackoff:         idleBackoff,
		ErrorBackoff:        errorBackoff,
		ShutdownGracePeriod: shutdownGracePeriod,
		LogLevel:            logLevel,
		LogFormat:           strings.TrimSpace(getEnvOrDefault("ECHOPOINT_LOG_FORMAT", defaultLogFormat)),
		MaxResponseBytes:    maxResponseBytes,
		Labels:              labels,

		MaxBufferedResponseBytes: maxBufferedResponseBytes,
		BashEnabled:              bashEnabled,
	}
	if err = loadBrowser(&config); err != nil {
		return Config{}, err
	}

	if validationErr := validate(config); validationErr != nil {
		return Config{}, validationErr
	}
	return config, nil
}

// loadBrowser reads the options of browser nodes (docs/technical/browser-node.md).
func loadBrowser(config *Config) error {
	var err error
	if config.BrowserEnabled, err = getBoolEnv("ECHOPOINT_BROWSER_ENABLED", false); err != nil {
		return err
	}
	if config.BrowserSandbox, err = getBoolEnv("ECHOPOINT_BROWSER_SANDBOX", false); err != nil {
		return err
	}
	config.BrowserMaxConcurrent, err = getIntEnv("ECHOPOINT_BROWSER_MAX_CONCURRENT", defaultBrowserMaxConcurrent)
	if err != nil {
		return err
	}
	config.BrowserPath = strings.TrimSpace(os.Getenv("ECHOPOINT_BROWSER_PATH"))
	config.BrowserNetwork = strings.TrimSpace(
		getEnvOrDefault("ECHOPOINT_BROWSER_NETWORK", node.BrowserNetworkPrivate))
	if config.BrowserMaxConcurrent < 1 {
		return errors.New("ECHOPOINT_BROWSER_MAX_CONCURRENT must be at least 1")
	}
	if config.BrowserNetwork != node.BrowserNetworkPrivate && config.BrowserNetwork != node.BrowserNetworkPublic {
		return errors.New("ECHOPOINT_BROWSER_NETWORK must be private or public")
	}
	return nil
}

func validate(config Config) error {
	if config.OrganizationID == "" {
		return errors.New("ECHOPOINT_ORGANIZATION_ID is required")
	}
	if config.RunnerAPIKey == "" {
		return errors.New("ECHOPOINT_RUNNER_API_KEY is required")
	}
	if config.RunnerID == "" {
		return errors.New("ECHOPOINT_RUNNER_ID is required")
	}
	if config.MaxParallelFlows < 1 {
		return errors.New("ECHOPOINT_MAX_PARALLEL_FLOWS must be at least 1")
	}
	if config.HeartbeatInterval <= 0 {
		return errors.New("ECHOPOINT_HEARTBEAT_INTERVAL must be positive")
	}
	if config.RequestTimeout <= 0 {
		return errors.New("ECHOPOINT_REQUEST_TIMEOUT must be positive")
	}
	if config.IdleBackoff <= 0 {
		return errors.New("ECHOPOINT_IDLE_BACKOFF must be positive")
	}
	if config.ErrorBackoff <= 0 {
		return errors.New("ECHOPOINT_ERROR_BACKOFF must be positive")
	}
	if config.ShutdownGracePeriod <= 0 {
		return errors.New("ECHOPOINT_SHUTDOWN_GRACE_PERIOD must be positive")
	}

	return nil
}

// MaxResponseBytes reads ECHOPOINT_MAX_RESPONSE_BYTES, the largest response
// body a request node reads, defaulting to 10 MiB.
func MaxResponseBytes() (int64, error) {
	limit, err := getIntEnv("ECHOPOINT_MAX_RESPONSE_BYTES", defaultMaxResponseBytes)
	if err != nil {
		return 0, err
	}
	if limit < 1 {
		return 0, errors.New("ECHOPOINT_MAX_RESPONSE_BYTES must be positive")
	}
	return int64(limit), nil
}

// MaxBufferedResponseBytes reads ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES, the
// response body bytes all request nodes of the process hold at once, defaulting
// to DefaultMaxBufferedResponseBytes.
func MaxBufferedResponseBytes() (int64, error) {
	budget, err := getIntEnv("ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES", DefaultMaxBufferedResponseBytes)
	if err != nil {
		return 0, err
	}
	if budget < 1 {
		return 0, errors.New("ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES must be positive")
	}
	return int64(budget), nil
}

func getMsBetweenRequests() (int, error) {
	value, err := getIntEnv("ECHOPOINT_MS_BETWEEN_REQUESTS", 0)
	if err != nil {
		return 0, err
	}
	if value < 0 || int64(value) > int64((1<<63-1)/time.Millisecond) {
		return 0, errors.New("ECHOPOINT_MS_BETWEEN_REQUESTS must be non-negative and fit a time.Duration")
	}
	return value, nil
}

func loadDotEnv(path string) error {
	file, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}

		return fmt.Errorf("open dotenv file: %w", err)
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("invalid dotenv line: %q", line)
		}

		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)

		if _, exists := os.LookupEnv(key); exists {
			continue
		}

		if setErr := os.Setenv(key, value); setErr != nil {
			return fmt.Errorf("set env %s: %w", key, setErr)
		}
	}

	if scanErr := scanner.Err(); scanErr != nil {
		return fmt.Errorf("scan dotenv file: %w", scanErr)
	}

	return nil
}

const maxRunnerLabels = 16

var runnerLabelPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// RunnerLabels reads ECHOPOINT_RUNNER_LABELS, a comma-separated list such as
// `dev-network`. Blank entries and repeats are dropped; an empty list leaves
// the runner on the control plane's `default` label.
func RunnerLabels() ([]string, error) {
	var labels []string
	for raw := range strings.SplitSeq(os.Getenv("ECHOPOINT_RUNNER_LABELS"), ",") {
		label := strings.TrimSpace(raw)
		if label == "" || slices.Contains(labels, label) {
			continue
		}
		if !runnerLabelPattern.MatchString(label) {
			return nil, fmt.Errorf(
				"ECHOPOINT_RUNNER_LABELS: label %q must be lowercase letters, digits and hyphens, "+
					"start with a letter or digit, and be at most 63 characters", label)
		}
		labels = append(labels, label)
	}
	if len(labels) > maxRunnerLabels {
		return nil, fmt.Errorf("ECHOPOINT_RUNNER_LABELS: at most %d labels, got %d", maxRunnerLabels, len(labels))
	}
	return labels, nil
}

func getEnvOrDefault(key, fallback string) string {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback
	}

	return value
}

func getIntEnv(key string, fallback int) (int, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback, nil
	}

	parsed, err := strconv.Atoi(value)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", key, err)
	}

	return parsed, nil
}

func getBoolEnv(key string, fallback bool) (bool, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback, nil
	}

	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return false, fmt.Errorf("parse %s: %w", key, err)
	}

	return parsed, nil
}

func getDurationEnv(key string, fallback time.Duration) (time.Duration, error) {
	value := strings.TrimSpace(os.Getenv(key))
	if value == "" {
		return fallback, nil
	}

	parsed, err := time.ParseDuration(value)
	if err != nil {
		return 0, fmt.Errorf("parse %s: %w", key, err)
	}

	return parsed, nil
}

func parseLogLevel(value string) (zerolog.Level, error) {
	level, err := zerolog.ParseLevel(strings.ToLower(strings.TrimSpace(value)))
	if err != nil {
		return zerolog.InfoLevel, fmt.Errorf("parse ECHOPOINT_LOG_LEVEL: %w", err)
	}

	return level, nil
}
