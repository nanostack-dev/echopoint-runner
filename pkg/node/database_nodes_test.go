package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	testPostgresURL = "postgres://app:s3cr3t%2Fpw@db.internal:5432/shop?sslmode=disable"
	testRedisURL    = "redis://:hunter22pass@cache.internal:6379/0"
)

func decodeNode(t *testing.T, kind, data string) (node.AnyNode, error) {
	t.Helper()
	return node.UnmarshalNode([]byte(`{"id":"db","type":"` + kind + `","data":` + data + `}`))
}

func TestPostgresNode_Validate(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{"valid", `{"url":"{{DB}}","statement":"select 1"}`, ""},
		{"url required", `{"statement":"select 1"}`, "url is required"},
		{"statement required", `{"url":"{{DB}}"}`, "statement is required"},
		{"statement blank", `{"url":"{{DB}}","statement":"  "}`, "statement is required"},
		{
			"statement template", `{"url":"{{DB}}","statement":"select {{x}}"}`,
			"pass values as params",
		},
		{"negative timeout", `{"url":"{{DB}}","statement":"select 1","timeout_ms":-1}`, "timeout_ms"},
		{"timeout too long", `{"url":"{{DB}}","statement":"select 1","timeout_ms":60001}`, "timeout_ms"},
		{"timeout at the maximum", `{"url":"{{DB}}","statement":"select 1","timeout_ms":60000}`, ""},
		{"rollback preview", `{"url":"{{DB}}","statement":"select 1","transaction":"rollback"}`, ""},
		{
			"unknown transaction",
			`{"url":"{{DB}}","statement":"select 1","transaction":"commit"}`,
			"transaction must be",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeNode(t, "postgres", tt.data)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestRedisNode_Validate(t *testing.T) {
	tests := []struct {
		name    string
		data    string
		wantErr string
	}{
		{"valid", `{"url":"{{R}}","command":"GET","args":["k"]}`, ""},
		{"subcommand form", `{"url":"{{R}}","command":"XGROUP|CREATE"}`, ""},
		{"command required", `{"url":"{{R}}"}`, "command is required"},
		{"url required", `{"command":"GET"}`, "url is required"},
		{"two tokens", `{"url":"{{R}}","command":"SET k"}`, "one token"},
		{"starts with digit", `{"url":"{{R}}","command":"1GET"}`, "one token"},
		{"timeout too long", `{"url":"{{R}}","command":"GET","timeout_ms":60001}`, "timeout_ms"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeNode(t, "redis", tt.data)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestRedisNode_RefusesDangerousCommands(t *testing.T) {
	refused := []string{
		"FLUSHALL", "FLUSHDB", "CONFIG", "SHUTDOWN", "DEBUG", "MODULE", "SCRIPT", "EVAL", "EVALSHA",
		"EVAL_RO", "EVALSHA_RO", "FUNCTION", "FCALL", "FCALL_RO", "ACL", "MONITOR", "SUBSCRIBE",
		"PSUBSCRIBE", "SSUBSCRIBE", "SYNC", "PSYNC", "REPLICAOF", "SLAVEOF", "MIGRATE", "CLUSTER",
		"FAILOVER", "SAVE", "BGSAVE", "BGREWRITEAOF",
	}
	for _, command := range refused {
		for _, spelled := range []string{command, strings.ToLower(command)} {
			_, err := decodeNode(t, "redis", `{"url":"{{R}}","command":"`+spelled+`"}`)
			require.Error(t, err, spelled)
			assert.Equal(t, "DATABASE_COMMAND_REFUSED", spi.ErrorCode(err), spelled)
		}
	}
	_, err := decodeNode(t, "redis", `{"url":"{{R}}","command":"config|get"}`)
	require.Error(t, err)
	assert.Equal(t, "DATABASE_COMMAND_REFUSED", spi.ErrorCode(err))
}

func TestDatabaseNodes_RegisterWithSkippedResults(t *testing.T) {
	base := spi.BaseExecutionResult{NodeID: "db"}
	pg, ok := node.NewSkippedResult(spi.KindPostgres, base)
	require.True(t, ok)
	_, isPG := pg.(*node.PostgresExecutionResult)
	assert.True(t, isPG)
	rd, ok := node.NewSkippedResult(spi.KindRedis, base)
	require.True(t, ok)
	_, isRedis := rd.(*node.RedisExecutionResult)
	assert.True(t, isRedis)

	decoded, err := decodeNode(t, "postgres", `{"url":"{{DB}}","statement":"select 1"}`)
	require.NoError(t, err)
	assert.Equal(t, spi.RunWhenOnSuccess, decoded.GetRunWhen())
}

func TestDatabaseNodes_SchemaInference(t *testing.T) {
	pg, err := decodeNode(t, "postgres", `{
		"url":"{{DATABASE_MAIN_URL}}","statement":"insert into t(a,b) values ($1,$2)",
		"params":["{{create.id}}",{"k":"{{name}}"},7]}`)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"DATABASE_MAIN_URL", "create.id", "name"}, pg.InputSchema())
	assert.Equal(t, []string{"rows_affected", "rows"}, pg.OutputSchema())

	withOutput := &node.PostgresNode{
		Outputs: []node.Output{
			{Name: "id", Extractor: extractors.JSONPathExtractor{Path: "$.rows[0].id"}},
		},
	}
	assert.Equal(t, []string{"rows_affected", "rows", "id"}, withOutput.OutputSchema())

	rd, err := decodeNode(t, "redis", `{"url":"{{CACHE_URL}}","command":"SET","args":["k:{{id}}","{{v}}"]}`)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"CACHE_URL", "id", "v"}, rd.InputSchema())
	assert.Equal(t, []string{"reply"}, rd.OutputSchema())
}

func TestDatabaseNodes_RefuseToRunOnACloudJob(t *testing.T) {
	t.Setenv("CLOUD_JOB_ID", "x")
	pg, err := decodeNode(t, "postgres", `{"url":"postgres://u:p@127.0.0.1:1/db","statement":"select 1"}`)
	require.NoError(t, err)
	rd, err := decodeNode(t, "redis", `{"url":"redis://127.0.0.1:1","command":"PING"}`)
	require.NoError(t, err)
	for _, n := range []node.AnyNode{pg, rd} {
		start := time.Now()
		result, execErr := n.Execute(spi.ExecutionContext{Inputs: map[string]any{}})
		require.Error(t, execErr)
		assert.Equal(t, "DATABASE_NEEDS_SELF_HOSTED_RUNNER", spi.ErrorCode(execErr))
		assert.Equal(t, "a database step runs only on a self-hosted runner or the CLI", execErr.Error())
		require.Error(t, result.GetError())
		assert.Less(t, time.Since(start), time.Second, "it must fail before dialing")
	}
}

func TestPostgresNode_ReportsAnUnresolvedReference(t *testing.T) {
	pg, err := decodeNode(t, "postgres", `{"url":"{{DATABASE_MAIN_URL}}","statement":"select 1"}`)
	require.NoError(t, err)
	_, execErr := pg.Execute(spi.ExecutionContext{Inputs: map[string]any{}})
	require.Error(t, execErr)
	assert.Equal(t, "NODE_INPUT_VALIDATION_FAILED", spi.ErrorCode(execErr))
}

func TestPostgresNode_RejectsAURLOfAnotherScheme(t *testing.T) {
	pg, err := decodeNode(t, "postgres", `{"url":"{{U}}","statement":"select 1"}`)
	require.NoError(t, err)
	_, execErr := pg.Execute(spi.ExecutionContext{Inputs: map[string]any{"U": "mysql://u:p@h/db"}})
	require.Error(t, execErr)
	assert.Equal(t, "DATABASE_INPUT_INVALID", spi.ErrorCode(execErr))
}

func TestPostgresValue_Conversion(t *testing.T) {
	id := uuid.MustParse("6b0c1f4e-0d4b-4c0a-8c53-0b9d6ad9f3a1")
	instant := time.Date(2024, 3, 5, 10, 11, 12, 123456000, time.UTC)
	numeric := pgtype.Numeric{}
	require.NoError(t, numeric.Scan("12345678901234567890.123456789"))

	tests := []struct {
		name string
		in   any
		want any
	}{
		{"null", nil, nil},
		{"text", "abc", "abc"},
		{"bigint", int64(9007199254740993), int64(9007199254740993)},
		{"oid", uint32(7), int64(7)},
		{"bool", true, true},
		{"uuid", [16]byte(id), id.String()},
		{"timestamp", instant, "2024-03-05T10:11:12.123456Z"},
		{"bytea", []byte{0, 1, 2, 255}, "AAEC/w=="},
		{"numeric keeps every digit", numeric, "12345678901234567890.123456789"},
		{"null numeric", pgtype.Numeric{}, nil},
		{"float", 1.5, 1.5},
		{"NaN", mathNaN(), "NaN"},
		{"time of day", pgtype.Time{Microseconds: 3_723_000_500, Valid: true}, "01:02:03.000500"},
		{
			"interval", pgtype.Interval{Months: 1, Days: 2, Microseconds: 3, Valid: true},
			map[string]any{"months": int64(1), "days": int64(2), "microseconds": int64(3)},
		},
		{"inet", netip.MustParsePrefix("10.0.0.1/32"), "10.0.0.1/32"},
		{
			"jsonb object", map[string]any{"a": []any{[16]byte(id), nil, "x"}},
			map[string]any{"a": []any{id.String(), nil, "x"}},
		},
		{
			"nested array", []any{[]any{int64(1), int64(2)}, []any{time.Time{}}},
			[]any{[]any{int64(1), int64(2)}, []any{"0001-01-01T00:00:00Z"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, node.PostgresValueForTest(tt.in))
		})
	}
}

func TestPostgresParam_BindsAWholeJSONNumberAsAnInteger(t *testing.T) {
	assert.Equal(t, int64(42), node.PostgresParamForTest(float64(42)))
	assert.InDelta(t, 4.5, node.PostgresParamForTest(4.5), 0)
	assert.Equal(t, "42", node.PostgresParamForTest("42"))
	assert.Nil(t, node.PostgresParamForTest(nil))
}

func TestPostgresResultBody_AnswersJSONPath(t *testing.T) {
	body := map[string]any{
		"rows_affected": int64(1),
		"rows": []any{
			map[string]any{"id": int64(9007199254740993), "name": "Ada"},
		},
		"command":        "INSERT 0 1",
		"rows_truncated": false,
	}
	rc := extractors.NewValueResponseContext(body)
	id, err := extractors.JSONPathExtractor{Path: "$.rows[0].id"}.Extract(rc)
	require.NoError(t, err)
	assert.EqualValues(t, int64(9007199254740993), id)
	name, err := extractors.JSONPathExtractor{Path: "$.rows[0].name"}.Extract(rc)
	require.NoError(t, err)
	assert.Equal(t, "Ada", name)
	affected, err := extractors.JSONPathExtractor{Path: "$.rows_affected"}.Extract(rc)
	require.NoError(t, err)
	assert.EqualValues(t, 1, affected)
}

func TestRedisReply_Conversion(t *testing.T) {
	assert.Nil(t, node.RedisReplyForTest(nil))
	assert.Equal(t, "OK", node.RedisReplyForTest("OK"))
	assert.Equal(t, int64(3), node.RedisReplyForTest(int64(3)))
	assert.InDelta(t, 1.5, node.RedisReplyForTest(1.5), 0)
	assert.Equal(t, true, node.RedisReplyForTest(true))
	assert.Equal(t, "a�b", node.RedisReplyForTest("a\xffb"))
	assert.Equal(t,
		[]any{"a", int64(1), nil, []any{"x"}},
		node.RedisReplyForTest([]any{"a", int64(1), nil, []any{"x"}}),
	)
	assert.Equal(t,
		map[string]any{"k": []any{int64(1)}, "7": "v"},
		node.RedisReplyForTest(map[any]any{"k": []any{int64(1)}, int64(7): "v"}),
	)
	assert.Equal(t, []any{"ERR boom"}, node.RedisReplyForTest([]any{redisServerError("ERR boom")}))
	encoded, err := json.Marshal(node.RedisReplyForTest([]any{map[any]any{"a": "b"}}))
	require.NoError(t, err)
	assert.JSONEq(t, `[{"a":"b"}]`, string(encoded))
}

func TestSanitizeDatabaseText_RemovesEveryFormOfTheSecret(t *testing.T) {
	const password = "s3cr3t/pw"
	texts := []string{
		"failed to connect to " + testPostgresURL,
		"dial: user app password " + password,
		"auth failed for app:s3cr3t%2Fpw",
		"auth failed for app:" + password,
		"percent form s3cr3t%2Fpw",
	}
	for _, text := range texts {
		cleaned := node.SanitizeDatabaseTextForTest(testPostgresURL, text)
		for _, leak := range []string{testPostgresURL, password, "s3cr3t%2Fpw", "app:" + password} {
			assert.NotContains(t, cleaned, leak, text)
		}
		assert.Contains(t, cleaned, redact.Mask)
	}
}

func TestSanitizeDatabaseText_HandlesAURLNetURLRefuses(t *testing.T) {
	const badURL = "postgres://app:p@ss:word@db.internal:notaport/shop"
	cleaned := node.SanitizeDatabaseTextForTest(
		badURL, `parse "`+badURL+`": invalid port ":notaport" after host; password p@ss:word`,
	)
	assert.NotContains(t, cleaned, badURL)
	assert.NotContains(t, cleaned, "p@ss:word")
}

func TestSanitizeDatabaseText_CoversAShortPasswordAndTheQueryPassword(t *testing.T) {
	cleaned := node.SanitizeDatabaseTextForTest("postgres://app:abc@db/shop", "bad password abc for app")
	assert.NotContains(t, cleaned, "abc")
	cleaned = node.SanitizeDatabaseTextForTest(
		"postgres://db/shop?user=app&password=q%26q-secret", "using q&q-secret and q%26q-secret",
	)
	assert.NotContains(t, cleaned, "q&q-secret")
	assert.NotContains(t, cleaned, "q%26q-secret")
}

func TestClassifyPostgresErrors(t *testing.T) {
	leaky := errors.New("failed to connect to " + testPostgresURL + ": password s3cr3t/pw")
	pgErr := func(code, message string) error { return &pgconn.PgError{Code: code, Message: message} }

	tests := []struct {
		name string
		err  *spi.UserError
		code string
	}{
		{
			"connect error",
			node.ClassifyPostgresConnectErrorForTest(leaky, false, testPostgresURL),
			"DATABASE_UNREACHABLE",
		},
		{
			"connect timeout",
			node.ClassifyPostgresConnectErrorForTest(context.DeadlineExceeded, true, testPostgresURL),
			"DATABASE_UNREACHABLE",
		},
		{
			"auth failure is unreachable",
			node.ClassifyPostgresConnectErrorForTest(
				pgErr("28P01", "password authentication failed"),
				false,
				testPostgresURL,
			),
			"DATABASE_UNREACHABLE",
		},
		{
			"read only", node.ClassifyPostgresStatementErrorForTest(
				pgErr("25006", "cannot execute INSERT in a read-only transaction"), false, false, testPostgresURL),
			"DATABASE_WRITES_NOT_ALLOWED",
		},
		{
			"other server error", node.ClassifyPostgresStatementErrorForTest(
				pgErr("23505", "duplicate key"), false, false, testPostgresURL),
			"DATABASE_STATEMENT_FAILED",
		},
		{
			"deadline after send", node.ClassifyPostgresStatementErrorForTest(
				context.DeadlineExceeded, true, true, testPostgresURL),
			"DATABASE_OUTCOME_UNKNOWN",
		},
		{
			"deadline wins over a server error", node.ClassifyPostgresStatementErrorForTest(
				pgErr("57014", "canceling statement"), true, true, testPostgresURL),
			"DATABASE_OUTCOME_UNKNOWN",
		},
		{
			"connection lost after send", node.ClassifyPostgresStatementErrorForTest(
				leaky, false, true, testPostgresURL),
			"DATABASE_OUTCOME_UNKNOWN",
		},
		{
			"local error on a live connection", node.ClassifyPostgresStatementErrorForTest(
				leaky, false, false, testPostgresURL),
			"DATABASE_STATEMENT_FAILED",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotNil(t, tt.err)
			assert.Equal(t, tt.code, tt.err.Code)
			for _, text := range []string{tt.err.Error(), tt.err.Message} {
				assert.NotContains(t, text, testPostgresURL)
				assert.NotContains(t, text, "s3cr3t")
				assert.NotContains(t, text, "app:")
			}
		})
	}
}

func TestClassifyRedisErrors(t *testing.T) {
	leaky := errors.New("dial " + testRedisURL + " with hunter22pass")
	notSafe := node.ClassifyRedisErrorForTest(leaky, false, testRedisURL)
	assert.Equal(t, "DATABASE_OUTCOME_UNKNOWN", notSafe.Code)
	assert.NotContains(t, notSafe.Error(), "hunter22pass")

	timedOut := node.ClassifyRedisErrorForTest(context.DeadlineExceeded, true, testRedisURL)
	assert.Equal(t, "DATABASE_OUTCOME_UNKNOWN", timedOut.Code)

	reply := node.ClassifyRedisErrorForTest(
		redisServerError("WRONGTYPE Operation against hunter22pass key"), false, testRedisURL,
	)
	assert.Equal(t, "DATABASE_COMMAND_FAILED", reply.Code)
	assert.Contains(t, reply.Message, "WRONGTYPE")
	assert.NotContains(t, reply.Error(), "hunter22pass")
}

type redisServerError string

func (e redisServerError) Error() string { return string(e) }

func (e redisServerError) RedisError() {}

func mathNaN() float64 {
	zero := 0.0
	return zero / zero
}
