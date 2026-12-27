package it_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	testutil "github.com/nanostack-dev/echopoint-runner/it/shared"
)

// optionalInput declares an optional input that the run leaves empty. It has a
// default when ref, the reference under test, is another one.
func optionalInput(ref string) map[string]any {
	nickname := map[string]any{"type": "string"}
	if ref != "input.nickname" {
		nickname["default"] = "Al"
	}
	return databaseNode("input", "input", map[string]any{"properties": map[string]any{"nickname": nickname}})
}

func Test_PostgresNode_NullInAParam(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	for ref, want := range map[string]map[string]any{
		"none.v":         {"text": "a<nil>%", "lone": "<nil>", "raw": nil},
		"input.nickname": {"text": "a%", "lone": "", "raw": nil},
	} {
		t.Run(ref, func(t *testing.T) {
			run := runDatabaseFlow(t, databaseURL, optionalInput(ref),
				pgNodeWith("none", "SELECT NULL::text AS v", false, nil, outputs(pathOutput("v", "$.rows[0].v"))),
				pgNode("read", "SELECT $1::text AS text, $2::text AS lone, $3::text AS raw", false,
					"a{{"+ref+"}}%", "{{"+ref+"}}", "{{{"+ref+"}}}"),
			)
			require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
			assert.Equal(t, []any{want}, run.node(t, "read")["rows"])
		})
	}
}

func Test_RedisNode_NullInAnArg(t *testing.T) {
	databaseURL := testutil.RedisURL(t)
	for ref, want := range map[string][]any{
		"none.v":         {"a<nil>b", "<nil>", ""},
		"input.nickname": {"ab", "", ""},
	} {
		t.Run(ref, func(t *testing.T) {
			key := uniqueName()
			run := runDatabaseFlow(t, databaseURL, optionalInput(ref),
				redisNodeWith("none", "GET", false, []any{key + ":missing"}, outputs(pathOutput("v", "$.reply"))),
				redisNode("write", "RPUSH", true, key, "a{{"+ref+"}}b", "{{"+ref+"}}", "{{{"+ref+"}}}"),
				redisNode("read", "LRANGE", false, key, "0", "-1"),
				redisNode("cleanup", "DEL", true, key),
			)
			require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
			assert.Equal(t, want, replyOf(t, run, "read"))
		})
	}
}
