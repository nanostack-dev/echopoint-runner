package it_test

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	testutil "github.com/nanostack-dev/echopoint-runner/it/shared"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

const redisURLEnv = "ECHOPOINT_TEST_REDIS_URL"

func redisNode(id, command string, writes bool, args ...any) map[string]any {
	return redisNodeWith(id, command, writes, args)
}

func redisNodeWith(id, command string, writes bool, args []any, extra ...map[string]any) map[string]any {
	return databaseNode(id, "redis", map[string]any{
		"url": "{{" + databaseURLInput + "}}", "command": command, "args": args, "writes_allowed": writes,
	}, extra...)
}

func replyOf(t *testing.T, run databaseRun, id string) any {
	t.Helper()
	return run.node(t, id)["reply"]
}

// redisCore is the write, read and read-only scenario every target runs.
func redisCore(t *testing.T, databaseURL string) {
	key := uniqueName()
	t.Cleanup(func() {
		runDatabaseFlow(t, databaseURL, redisNode("cleanup", "DEL", true, key, key+":h"))
	})

	run := runDatabaseFlow(t, databaseURL,
		redisNodeWith("set", "SET", true, []any{key, "world"},
			assertions(pathAssertion("$.reply", "OK"))),
		redisNodeWith("get", "GET", false, []any{key},
			assertions(pathAssertion("$.reply", "world")),
			outputs(pathOutput("value", "$.reply"))),
	)
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.Equal(t, "OK", replyOf(t, run, "set"))
	assert.Equal(t, "world", replyOf(t, run, "get"))
	assert.Equal(t, "world", run.result.FinalOutputs["get.value"])

	// A read-only step refuses a write and writes nothing.
	denied := runDatabaseFlow(t, databaseURL, redisNode("denied", "SET", false, key, "changed"))
	require.False(t, denied.result.Success)
	assert.Equal(t, "DATABASE_WRITES_NOT_ALLOWED", denied.errorCode(t, "denied"))
	after := runDatabaseFlow(t, databaseURL, redisNode("after", "GET", false, key))
	assert.Equal(t, "world", replyOf(t, after, "after"))
}

func Test_RedisNode_CoreOnTheConfiguredServer(t *testing.T) {
	databaseURL := os.Getenv(redisURLEnv)
	if databaseURL == "" {
		t.Skipf("%s is not set", redisURLEnv)
	}
	redisCore(t, databaseURL)
}

// Redis and Valkey answer every scenario the same way.
func Test_RedisNode_Servers(t *testing.T) {
	servers := map[string]func(*testing.T) string{
		"redis":  testutil.RedisURL,
		"valkey": testutil.ValkeyURL,
	}
	for name, start := range servers {
		t.Run(name, func(t *testing.T) {
			databaseURL := start(t)
			t.Run("core", func(t *testing.T) { redisCore(t, databaseURL) })
			t.Run("commands", func(t *testing.T) { redisCommands(t, databaseURL) })
			t.Run("read only", func(t *testing.T) { redisReadOnly(t, databaseURL) })
			t.Run("failures", func(t *testing.T) { redisFailures(t, databaseURL) })
			t.Run("secrecy", func(t *testing.T) { redisSecrecy(t, databaseURL) })
		})
	}
}

func redisCommands(t *testing.T, databaseURL string) {
	key := uniqueName()
	run := runDatabaseFlow(t, databaseURL,
		redisNode("hset", "HSET", true, key+":h", "field", "1", "other", "x"),
		redisNode("hgetall", "HGETALL", false, key+":h"),
		redisNode("missing", "GET", false, key+":absent"),
		redisNode("xadd", "XADD", true, key+":s", "*", "kind", "created"),
		redisNode("publish", "PUBLISH", true, key+":c", "payload"),
		redisNode("del", "DEL", true, key+":h", key+":s"),
	)
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.EqualValues(t, 2, replyOf(t, run, "hset"))
	assert.Equal(t, []any{"field", "1", "other", "x"}, replyOf(t, run, "hgetall"))
	assert.Nil(t, replyOf(t, run, "missing"), "a missing key is a nil reply")
	assert.Regexp(t, `^\d+-\d+$`, replyOf(t, run, "xadd"))
	assert.EqualValues(t, 0, replyOf(t, run, "publish"), "no subscriber")
	assert.EqualValues(t, 2, replyOf(t, run, "del"))
}

func redisReadOnly(t *testing.T, databaseURL string) {
	key := uniqueName()
	cases := map[string][]any{
		"SET":      {key, "v"},
		"PUBLISH":  {key, "payload"},
		"SPUBLISH": {key, "payload"},
		"XGROUP":   {"CREATE", key, "group", "$", "MKSTREAM"},
		"NOSUCH":   {key},
	}
	for command, args := range cases {
		t.Run(command, func(t *testing.T) {
			run := runDatabaseFlow(t, databaseURL, redisNodeWith("write", command, false, args))
			require.False(t, run.result.Success)
			assert.Equal(t, "DATABASE_WRITES_NOT_ALLOWED", run.errorCode(t, "write"))
		})
	}
	for _, command := range []string{"GET", "EXISTS", "TYPE", "PING"} {
		run := runDatabaseFlow(t, databaseURL, redisNodeWith("read", command, false, []any{key}))
		assert.True(t, run.result.Success, "%s must run read-only: %s", command, run.reported(t))
	}
	run := runDatabaseFlow(t, databaseURL, redisNodeWith("info", "XINFO", false, []any{"STREAM", key + ":none"}))
	assert.NotEqual(t, "DATABASE_WRITES_NOT_ALLOWED", run.errorCode(t, "info"), "XINFO is a read subcommand")
}

func redisFailures(t *testing.T, databaseURL string) {
	key := uniqueName()
	t.Cleanup(func() { runDatabaseFlow(t, databaseURL, redisNode("cleanup", "DEL", true, key)) })

	wrongType := runDatabaseFlow(t, databaseURL,
		redisNode("set", "SET", true, key, "text"),
		redisNode("push", "LPUSH", true, key, "x"),
	)
	require.False(t, wrongType.result.Success)
	assert.Equal(t, "DATABASE_COMMAND_FAILED", wrongType.errorCode(t, "push"))
	assert.Contains(t, wrongType.node(t, "push")["error_message"], "WRONGTYPE")

	blocking := redisNode("block", "BLPOP", true, key+":queue", 10)
	blocking["data"].(map[string]any)["timeout_ms"] = 500
	timedOut := runDatabaseFlow(t, databaseURL, blocking)
	require.False(t, timedOut.result.Success)
	assert.Equal(t, "DATABASE_OUTCOME_UNKNOWN", timedOut.errorCode(t, "block"))
	assert.Less(t, timedOut.elapsed.Seconds(), 5.0)

	badPassword := "redis://:wrong-password-1" + databaseURL[len("redis://:"+testutil.RedisPassword()):]
	unauthorized := runDatabaseFlow(t, badPassword, redisNode("ping", "GET", false, key))
	require.False(t, unauthorized.result.Success)
	assert.Equal(t, "DATABASE_UNREACHABLE", unauthorized.errorCode(t, "ping"))

	down := runDatabaseFlow(t, "redis://:never-reported@127.0.0.1:1/0", redisNode("down", "GET", false, key))
	assert.Equal(t, "DATABASE_UNREACHABLE", down.errorCode(t, "down"))
	assert.NotContains(t, down.reported(t), "never-reported")
}

func redisSecrecy(t *testing.T, databaseURL string) {
	run := runDatabaseFlow(t, databaseURL, redisNode("probe", "PING", false))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	reported := run.reported(t)
	assert.NotContains(t, reported, databaseURL)
	assert.NotContains(t, reported, testutil.RedisPassword())
	assert.Contains(t, reported, redact.Mask)
}

// The reply of a node is an output, so a short secret output taken from it is
// masked in the reply too.
func Test_RedisNode_ShortSecretOutputIsMaskedInTheReply(t *testing.T) {
	databaseURL := testutil.RedisURL(t)
	key := uniqueName()
	t.Cleanup(func() { runDatabaseFlow(t, databaseURL, redisNode("cleanup", "DEL", true, key)) })
	run := runDatabaseFlow(t, databaseURL,
		redisNode("set", "SET", true, key, "4821"),
		redisNodeWith("get", "GET", false, []any{key}, map[string]any{"outputs": []any{map[string]any{
			"name": "pin", "secret": true, "extractor": map[string]any{"type": "json_path", "path": "$.reply"},
		}}}),
	)
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	encoded, err := json.Marshal(run.result.ExecutionResults["get"])
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "4821")
	assert.NotContains(t, fmt.Sprint(run.result.FinalOutputs), "4821")
}
