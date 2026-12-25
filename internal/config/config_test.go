package config_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/config"
)

func TestMaxResponseBytesDefaultsToTenMebibytes(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_RESPONSE_BYTES", "")

	limit, err := config.MaxResponseBytes()

	require.NoError(t, err)
	assert.Equal(t, int64(10<<20), limit)
}

func TestMaxResponseBytesReadsTheEnvironment(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_RESPONSE_BYTES", "2097152")

	limit, err := config.MaxResponseBytes()

	require.NoError(t, err)
	assert.Equal(t, int64(2<<20), limit)
}

func TestMaxResponseBytesRejectsZero(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_RESPONSE_BYTES", "0")

	_, err := config.MaxResponseBytes()

	require.EqualError(t, err, "ECHOPOINT_MAX_RESPONSE_BYTES must be positive")
}

func TestMaxBufferedResponseBytesDefaultsTo128Mebibytes(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES", "")

	budget, err := config.MaxBufferedResponseBytes()

	require.NoError(t, err)
	assert.Equal(t, int64(128<<20), budget)
}

func TestMaxBufferedResponseBytesReadsTheEnvironment(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES", "67108864")

	budget, err := config.MaxBufferedResponseBytes()

	require.NoError(t, err)
	assert.Equal(t, int64(64<<20), budget)
}

func TestMaxBufferedResponseBytesRejectsZero(t *testing.T) {
	t.Setenv("ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES", "0")

	_, err := config.MaxBufferedResponseBytes()

	require.EqualError(t, err, "ECHOPOINT_MAX_BUFFERED_RESPONSE_BYTES must be positive")
}

func TestLoadMsBetweenRequests(t *testing.T) {
	t.Setenv("ECHOPOINT_ORGANIZATION_ID", "test-org")
	t.Setenv("ECHOPOINT_RUNNER_API_KEY", "test-key")
	t.Setenv("ECHOPOINT_RUNNER_ID", "test-runner")
	for _, tc := range []struct {
		value   string
		want    int
		invalid bool
	}{
		{"", 0, false}, {"0", 0, false}, {"100", 100, false},
		{"-1", 0, true}, {"100ms", 0, true}, {"1.5", 0, true}, {"9223372036855", 0, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("ECHOPOINT_MS_BETWEEN_REQUESTS", tc.value)
			cfg, err := config.Load()
			if tc.invalid {
				require.ErrorContains(t, err, "ECHOPOINT_MS_BETWEEN_REQUESTS")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.MsBetweenRequests)
		})
	}
}

func TestLoadBashEnabled(t *testing.T) {
	t.Setenv("ECHOPOINT_ORGANIZATION_ID", "test-org")
	t.Setenv("ECHOPOINT_RUNNER_API_KEY", "test-key")
	t.Setenv("ECHOPOINT_RUNNER_ID", "test-runner")
	for _, tc := range []struct {
		value   string
		want    bool
		invalid bool
	}{
		{"", false, false}, {"false", false, false}, {"true", true, false}, {"1", true, false},
		{"yes", false, true},
	} {
		t.Run(tc.value, func(t *testing.T) {
			t.Setenv("ECHOPOINT_BASH_ENABLED", tc.value)
			cfg, err := config.Load()
			if tc.invalid {
				require.ErrorContains(t, err, "ECHOPOINT_BASH_ENABLED")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.BashEnabled)
		})
	}
}

func TestRunnerLabelsDefaultsToNone(t *testing.T) {
	t.Setenv("ECHOPOINT_RUNNER_LABELS", "")

	labels, err := config.RunnerLabels()

	require.NoError(t, err)
	assert.Empty(t, labels)
}

func TestRunnerLabelsReadsACommaSeparatedList(t *testing.T) {
	t.Setenv("ECHOPOINT_RUNNER_LABELS", " dev-network, default ,dev-network,")

	labels, err := config.RunnerLabels()

	require.NoError(t, err)
	assert.Equal(t, []string{"dev-network", "default"}, labels)
}

func TestRunnerLabelsRejectsAnInvalidLabel(t *testing.T) {
	t.Setenv("ECHOPOINT_RUNNER_LABELS", "dev-network,Dev Network")

	_, err := config.RunnerLabels()

	require.EqualError(t, err,
		`ECHOPOINT_RUNNER_LABELS: label "Dev Network" must be lowercase letters, digits and hyphens, `+
			`start with a letter or digit, and be at most 63 characters`)
}

func TestRunnerLabelsRejectsMoreThanSixteen(t *testing.T) {
	t.Setenv("ECHOPOINT_RUNNER_LABELS", "a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q")

	_, err := config.RunnerLabels()

	require.EqualError(t, err, "ECHOPOINT_RUNNER_LABELS: at most 16 labels, got 17")
}

func TestLoadBrowserOptions(t *testing.T) {
	t.Setenv("ECHOPOINT_ORGANIZATION_ID", "test-org")
	t.Setenv("ECHOPOINT_RUNNER_API_KEY", "test-key")
	t.Setenv("ECHOPOINT_RUNNER_ID", "test-runner")

	cfg, err := config.Load()
	require.NoError(t, err)
	assert.False(t, cfg.BrowserEnabled)
	assert.False(t, cfg.BrowserSandbox)
	assert.Equal(t, 2, cfg.BrowserMaxConcurrent)
	assert.Equal(t, "private", cfg.BrowserNetwork)

	for name, value := range map[string]string{
		"ECHOPOINT_BROWSER_ENABLED":        "yes",
		"ECHOPOINT_BROWSER_SANDBOX":        "yes",
		"ECHOPOINT_BROWSER_MAX_CONCURRENT": "0",
		"ECHOPOINT_BROWSER_NETWORK":        "all",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			_, loadErr := config.Load()
			require.ErrorContains(t, loadErr, name)
		})
	}

	t.Setenv("ECHOPOINT_BROWSER_ENABLED", "true")
	t.Setenv("ECHOPOINT_BROWSER_SANDBOX", "true")
	t.Setenv("ECHOPOINT_BROWSER_MAX_CONCURRENT", "5")
	t.Setenv("ECHOPOINT_BROWSER_NETWORK", "public")
	t.Setenv("ECHOPOINT_BROWSER_PATH", "/opt/chromium")
	cfg, err = config.Load()
	require.NoError(t, err)
	assert.True(t, cfg.BrowserEnabled)
	assert.True(t, cfg.BrowserSandbox)
	assert.Equal(t, 5, cfg.BrowserMaxConcurrent)
	assert.Equal(t, "public", cfg.BrowserNetwork)
	assert.Equal(t, "/opt/chromium", cfg.BrowserPath)
}
