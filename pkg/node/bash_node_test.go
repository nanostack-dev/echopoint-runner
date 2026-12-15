//go:build linux || darwin

package node_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func decodeBash(t *testing.T, data string) (node.AnyNode, error) {
	t.Helper()
	return node.UnmarshalNode([]byte(`{"id":"sh","type":"bash","data":` + data + `}`))
}

func runBashNode(t *testing.T, data string, inputs map[string]any) (*node.BashExecutionResult, error) {
	t.Helper()
	n, err := decodeBash(t, data)
	require.NoError(t, err)
	if inputs == nil {
		inputs = map[string]any{}
	}
	ctx := node.WithBashEnabled(context.Background(), true)
	result, execErr := n.Execute(spi.ExecutionContext{Ctx: ctx, Inputs: inputs})
	typed, ok := result.(*node.BashExecutionResult)
	require.True(t, ok, "result is %T", result)
	return typed, execErr
}

// processGone reports whether pid no longer runs. A dead orphan stays a zombie
// until its new parent reaps it, which a container's PID 1 may never do, so a
// zombie counts as gone.
func processGone(pid int) bool {
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) || isZombie(pid) {
			return true
		}
		time.Sleep(20 * time.Millisecond)
	}
	return false
}

// isZombie reads the process state on Linux; elsewhere it reports false.
func isZombie(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	_, afterName, found := strings.Cut(string(stat), ") ")
	return found && strings.HasPrefix(afterName, "Z")
}

func TestBashNode_Validate(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{"valid", `{"command":"echo hi","env":{"NAME":"{{create.name}}","_X1":"a"},"timeout_ms":1000}`, ""},
		{"command required", `{}`, "command is required"},
		{"command blank", `{"command":"  "}`, "command is required"},
		{"command too long", `{"command":"` + strings.Repeat("a", 64<<10+1) + `"}`, "at most 65536"},
		{"command at the maximum", `{"command":"` + strings.Repeat("a", 64<<10) + `"}`, ""},
		{"template in command", `{"command":"echo {{create.name}}"}`, "must not contain {{ }} templates"},
		{"lowercase env key", `{"command":"true","env":{"name":"x"}}`, "must match"},
		{"env key with a dash", `{"command":"true","env":{"MY-KEY":"x"}}`, "must match"},
		{"env key starting with a digit", `{"command":"true","env":{"1X":"x"}}`, "must match"},
		{"env sets PATH", `{"command":"true","env":{"PATH":"/tmp"}}`, "reserved"},
		{"env sets BASH_ENV", `{"command":"true","env":{"BASH_ENV":"/tmp/x"}}`, "reserved"},
		{"env sets a loader variable", `{"command":"true","env":{"LD_PRELOAD":"/tmp/x.so"}}`, "reserved"},
		{"negative timeout", `{"command":"true","timeout_ms":-1}`, "timeout_ms"},
		{"timeout too long", `{"command":"true","timeout_ms":600001}`, "timeout_ms"},
		{"timeout at the maximum", `{"command":"true","timeout_ms":600000}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeBash(t, tt.data)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	env := map[string]string{}
	for i := range 33 {
		env["K"+strconv.Itoa(i)] = "v"
	}
	tooMany := &node.BashNode{Data: node.BashData{Command: "true", Env: env}}
	require.ErrorContains(t, tooMany.Validate(), "at most 32")
}

func TestBashNode_RegistersWithSkippedResultAndSchemas(t *testing.T) {
	skipped, ok := node.NewSkippedResult(spi.KindBash, spi.BaseExecutionResult{NodeID: "sh"})
	require.True(t, ok)
	_, isBash := skipped.(*node.BashExecutionResult)
	assert.True(t, isBash)

	n, err := decodeBash(t, `{"command":"echo","env":{"A":"{{create.id}}","B":"x-{{name}}","C":"plain"}}`)
	require.NoError(t, err)
	assert.Equal(t, spi.RunWhenOnSuccess, n.GetRunWhen())
	assert.Equal(t, []string{"create.id", "name"}, n.InputSchema())
	assert.Equal(t, []string{
		"exit_code", "stdout", "stderr", "stdout_truncated", "stderr_truncated", "duration_ms",
	}, n.OutputSchema())
}

func TestBashNode_ExitZeroReportsStdout(t *testing.T) {
	result, err := runBashNode(t,
		`{"command":"printf 'hello %s' \"$NAME\"; printf oops >&2","env":{"NAME":"{{create.name}}"}}`,
		map[string]any{"create.name": "world"})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hello world", result.Stdout)
	assert.Equal(t, "oops", result.Stderr)
	assert.Equal(t, map[string]any{
		"exit_code": 0, "stdout": "hello world", "stderr": "oops",
		"stdout_truncated": false, "stderr_truncated": false, "duration_ms": result.DurationMs,
	}, result.Outputs)
	require.NotNil(t, result.AssertionContext(), "the outputs feed the engine's assertion pass")
}

func TestBashNode_NonZeroExitFailsAndKeepsOutputs(t *testing.T) {
	result, err := runBashNode(t, `{"command":"echo partial; exit 3"}`, nil)
	require.Error(t, err)
	assert.Equal(t, "BASH_EXIT_NONZERO", spi.ErrorCode(err))
	assert.Equal(t, "command exited with status 3", err.Error())
	require.NotNil(t, result.ErrorCode)
	assert.Equal(t, "BASH_EXIT_NONZERO", *result.ErrorCode)
	assert.Equal(t, "command exited with status 3", *result.ErrorMsg)
	assert.Equal(t, 3, result.Outputs["exit_code"])
	assert.Equal(t, "partial\n", result.Outputs["stdout"])
}

func TestBashNode_TimeoutKillsTheProcessGroup(t *testing.T) {
	start := time.Now()
	result, err := runBashNode(t, `{"command":"sleep 300 & echo $!; wait","timeout_ms":300}`, nil)
	require.Error(t, err)
	assert.Equal(t, "BASH_TIMEOUT", spi.ErrorCode(err))
	assert.Less(t, time.Since(start), 5*time.Second)

	pid, convErr := strconv.Atoi(strings.TrimSpace(result.Stdout))
	require.NoError(t, convErr, "stdout %q", result.Stdout)
	assert.True(t, processGone(pid), "the child sleep %d survived the timeout", pid)
}

func TestBashNode_KillsABackgroundChildAfterExit(t *testing.T) {
	start := time.Now()
	result, err := runBashNode(t, `{"command":"sleep 300 & echo $!"}`, nil)
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 5*time.Second, "a child holding stdout must not block the step")
	pid, convErr := strconv.Atoi(strings.TrimSpace(result.Stdout))
	require.NoError(t, convErr)
	assert.True(t, processGone(pid), "the background sleep %d outlived the step", pid)
}

func TestBashNode_CancelKillsTheProcessGroup(t *testing.T) {
	n, err := decodeBash(t, `{"command":"sleep 300"}`)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(node.WithBashEnabled(context.Background(), true))
	time.AfterFunc(200*time.Millisecond, cancel)
	start := time.Now()
	_, execErr := n.Execute(spi.ExecutionContext{Ctx: ctx, Inputs: map[string]any{}})
	require.Error(t, execErr)
	assert.Equal(t, "BASH_CANCELLED", spi.ErrorCode(execErr))
	assert.Less(t, time.Since(start), 5*time.Second)
}

func TestBashNode_DoesNotInheritTheRunnerEnvironment(t *testing.T) {
	t.Setenv("ECHOPOINT_API_KEY", "runner-secret-never-visible")
	t.Setenv("ECHOPOINT_RUNNER_API_KEY", "runner-secret-never-visible")
	const command = `env; [ \"$(cd \"$HOME\" && pwd -P)\" = \"$(pwd -P)\" ] && echo home-is-workdir`
	result, err := runBashNode(t, `{"command":"`+command+`","env":{"GREETING":"hi"}}`, nil)
	require.NoError(t, err)
	assert.NotContains(t, result.Stdout, "runner-secret-never-visible")
	assert.NotContains(t, result.Stdout, "ECHOPOINT_")

	lines := strings.Split(strings.TrimSpace(result.Stdout), "\n")
	assert.Equal(t, "home-is-workdir", lines[len(lines)-1], "HOME is the working directory")
	vars := map[string]string{}
	for _, line := range lines[:len(lines)-1] {
		key, value, _ := strings.Cut(line, "=")
		vars[key] = value
	}
	assert.Equal(t, os.Getenv("PATH"), vars["PATH"])
	assert.Equal(t, "C.UTF-8", vars["LANG"])
	assert.Equal(t, "hi", vars["GREETING"])
	for key := range vars {
		// bash itself sets PWD, SHLVL, OLDPWD and _.
		assert.Contains(t, []string{"PATH", "HOME", "LANG", "GREETING", "PWD", "SHLVL", "OLDPWD", "_"}, key)
	}
	_, statErr := os.Stat(vars["HOME"])
	assert.True(t, os.IsNotExist(statErr), "the working directory %s is removed after the run", vars["HOME"])
}

func TestBashNode_TruncatesEachStreamAt64KiB(t *testing.T) {
	result, err := runBashNode(t,
		`{"command":"head -c 200000 /dev/zero | tr '\\0' a; head -c 10 /dev/zero | tr '\\0' b >&2"}`, nil)
	require.NoError(t, err)
	assert.Len(t, result.Stdout, 64<<10)
	assert.True(t, result.StdoutTruncated)
	assert.Equal(t, "bbbbbbbbbb", result.Stderr)
	assert.False(t, result.StderrTruncated)

	exact, err := runBashNode(t, `{"command":"head -c 65536 /dev/zero | tr '\\0' a"}`, nil)
	require.NoError(t, err)
	assert.Len(t, exact.Stdout, 64<<10)
	assert.False(t, exact.StdoutTruncated)
}

func TestBashNode_FailsWhenTheRunnerDidNotEnableIt(t *testing.T) {
	n, err := decodeBash(t, `{"command":"touch should-not-exist"}`)
	require.NoError(t, err)
	result, execErr := n.Execute(spi.ExecutionContext{Inputs: map[string]any{}})
	require.Error(t, execErr)
	assert.Equal(t, node.BashNotEnabledCode, spi.ErrorCode(execErr))
	require.Error(t, result.GetError())

	disabled := node.WithBashEnabled(context.Background(), false)
	_, execErr = n.Execute(spi.ExecutionContext{Ctx: disabled, Inputs: map[string]any{}})
	assert.Equal(t, node.BashNotEnabledCode, spi.ErrorCode(execErr))
}

func TestBashNode_RefusesToRunOnACloudJob(t *testing.T) {
	t.Setenv("CLOUD_JOB_ID", "x")
	n, err := decodeBash(t, `{"command":"echo hi"}`)
	require.NoError(t, err)
	ctx := node.WithBashEnabled(context.Background(), true)
	result, execErr := n.Execute(spi.ExecutionContext{Ctx: ctx, Inputs: map[string]any{}})
	require.Error(t, execErr)
	assert.Equal(t, "BASH_NEEDS_SELF_HOSTED_RUNNER", spi.ErrorCode(execErr))
	assert.Nil(t, result.GetOutputs())
}

func TestBashNode_ReportsAnUnresolvedReference(t *testing.T) {
	result, err := runBashNode(t, `{"command":"echo","env":{"A":"{{create.id}}"}}`, nil)
	require.Error(t, err)
	assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", spi.ErrorCode(err))
	assert.Equal(t, "missing required input: create.id", *result.ErrorMsg)
}

func TestBashNode_PassesANonTextValueAsJSON(t *testing.T) {
	result, err := runBashNode(t, `{"command":"printf %s \"$ITEM\"","env":{"ITEM":"{{create.item}}"}}`,
		map[string]any{"create.item": map[string]any{"id": 7}})
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":7}`, result.Stdout)
}
