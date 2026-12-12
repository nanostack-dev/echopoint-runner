package tailnet_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/cmd/runner/internal/tailnet"
)

func env(values map[string]string) func(string) string {
	return func(key string) string { return values[key] }
}

func TestLoadConfig_OffWhenNothingIsSet(t *testing.T) {
	_, enabled, err := tailnet.LoadConfig(env(nil))
	require.NoError(t, err)
	assert.False(t, enabled)
}

func TestLoadConfig_AuthKeyWithoutStateDirIsRefused(t *testing.T) {
	_, _, err := tailnet.LoadConfig(env(map[string]string{"ECHOPOINT_TAILSCALE_AUTH_KEY": "tskey-auth-x"}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ECHOPOINT_TAILSCALE_STATE_DIR")
	assert.NotContains(t, err.Error(), "tskey-auth-x")
}

func TestLoadConfig_StateDirAloneReusesTheStoredDevice(t *testing.T) {
	config, enabled, err := tailnet.LoadConfig(env(map[string]string{"ECHOPOINT_TAILSCALE_STATE_DIR": " /var/lib/ts "}))
	require.NoError(t, err)
	assert.True(t, enabled)
	assert.Equal(t, tailnet.Config{StateDir: "/var/lib/ts", Hostname: "echopoint-runner", AcceptRoutes: true}, config)
}

func TestLoadConfig_ReadsEveryVariable(t *testing.T) {
	config, enabled, err := tailnet.LoadConfig(env(map[string]string{
		"ECHOPOINT_TAILSCALE_AUTH_KEY":      "tskey-auth-x",
		"ECHOPOINT_TAILSCALE_STATE_DIR":     "/state",
		"ECHOPOINT_TAILSCALE_HOSTNAME":      "runner-eu",
		"ECHOPOINT_TAILSCALE_CONTROL_URL":   "https://headscale.example.test",
		"ECHOPOINT_TAILSCALE_ACCEPT_ROUTES": "false",
	}))
	require.NoError(t, err)
	assert.True(t, enabled)
	assert.Equal(t, tailnet.Config{
		AuthKey: "tskey-auth-x", StateDir: "/state", Hostname: "runner-eu",
		ControlURL: "https://headscale.example.test", AcceptRoutes: false,
	}, config)
}

func TestLoadConfig_RejectsAnUnparsableAcceptRoutes(t *testing.T) {
	_, _, err := tailnet.LoadConfig(env(map[string]string{
		"ECHOPOINT_TAILSCALE_STATE_DIR":     "/state",
		"ECHOPOINT_TAILSCALE_ACCEPT_ROUTES": "maybe",
	}))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ECHOPOINT_TAILSCALE_ACCEPT_ROUTES")
}

func TestCheckStateDir_CreatesTheDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "tailscale")
	require.NoError(t, tailnet.CheckStateDirForTest(dir))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the write check leaves nothing behind")
}

func TestCheckStateDir_RefusesAReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to read-only directories")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	err := tailnet.CheckStateDirForTest(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not writable")
}
