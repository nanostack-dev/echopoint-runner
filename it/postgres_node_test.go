package it_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	testutil "github.com/nanostack-dev/echopoint-runner/it/shared"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

const postgresURLEnv = "ECHOPOINT_TEST_POSTGRES_URL"

func pgNode(id, statement string, writes bool, params ...any) map[string]any {
	return databaseNode(id, "postgres", map[string]any{
		"url": "{{" + databaseURLInput + "}}", "statement": statement, "params": params, "writes_allowed": writes,
	})
}

// pgPreview is a writing step that a step run previews with a rollback.
func pgPreview(id, statement string, params []any, extra ...map[string]any) map[string]any {
	return databaseNode(id, "postgres", map[string]any{
		"url": "{{" + databaseURLInput + "}}", "statement": statement, "params": params, "writes_allowed": true,
		"transaction": "rollback",
	}, extra...)
}

func pgNodeWith(id, statement string, writes bool, params []any, extra ...map[string]any) map[string]any {
	return databaseNode(id, "postgres", map[string]any{
		"url": "{{" + databaseURLInput + "}}", "statement": statement, "params": params, "writes_allowed": writes,
	}, extra...)
}

// createTable creates a table for a test and drops it when the test ends.
func createTable(t *testing.T, databaseURL, table string) {
	t.Helper()
	create := runDatabaseFlow(t, databaseURL, pgNode("create", "CREATE TABLE "+table+
		" (id bigserial PRIMARY KEY, name text NOT NULL, age integer)", true))
	require.True(t, create.result.Success, "create table: %s", create.reported(t))
	t.Cleanup(func() {
		runDatabaseFlow(t, databaseURL, pgNode("drop", "DROP TABLE IF EXISTS "+table, true))
	})
}

// postgresCore is the write, read and read-only scenario every target runs,
// the containers and the server named by ECHOPOINT_TEST_POSTGRES_URL.
func postgresCore(t *testing.T, databaseURL string) {
	table := uniqueName()
	createTable(t, databaseURL, table)

	insert := pgNodeWith(
		"insert", "INSERT INTO "+table+" (name, age) VALUES ($1, $2) RETURNING id, name",
		true, []any{"Ada", 42},
		assertions(
			pathAssertion("$.rows_affected", 1),
			pathAssertion("$.rows[0].name", "Ada"),
			pathAssertion("$.command", "INSERT 0 1"),
		),
		outputs(pathOutput("id", "$.rows[0].id")),
	)
	read := pgNodeWith(
		"read", "SELECT name, age FROM "+table+" WHERE id = $1", false, []any{"{{insert.id}}"},
		assertions(
			pathAssertion("$.rows[0].name", "Ada"),
			pathAssertion("$.rows[0].age", 42),
		),
	)
	run := runDatabaseFlow(t, databaseURL, insert, read)
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	inserted := run.node(t, "insert")
	assert.EqualValues(t, 1, inserted["rows_affected"])
	assert.Equal(t, false, inserted["rows_truncated"])
	assert.Equal(t, "INSERT 0 1", inserted["command"])
	assert.Equal(t, "1", fmt.Sprint(run.result.FinalOutputs["insert.id"]))
	assert.NotContains(t, run.reported(t), databaseURL)

	// A read-only step refuses a write and writes nothing.
	denied := runDatabaseFlow(t, databaseURL, pgNode(
		"denied", "INSERT INTO "+table+" (name) VALUES ($1)", false, "Grace",
	))
	require.False(t, denied.result.Success)
	assert.Equal(t, "DATABASE_WRITES_NOT_ALLOWED", denied.errorCode(t, "denied"))

	// The statement cannot switch the read-only mode off and commit itself.
	bypass := runDatabaseFlow(t, databaseURL, pgNode(
		"bypass", "DO $$ BEGIN SET default_transaction_read_only = off; COMMIT; "+
			"INSERT INTO "+table+" (name) VALUES ('Mallory'); COMMIT; END $$", false,
	))
	require.False(t, bypass.result.Success, "a read-only step wrote: %s", bypass.reported(t))

	count := runDatabaseFlow(t, databaseURL, pgNodeWith(
		"count", "SELECT count(*)::int AS n FROM "+table, false, nil,
		assertions(pathAssertion("$.rows[0].n", 1)),
	))
	assert.True(t, count.result.Success, "only the first row exists: %s", count.reported(t))
}

func Test_PostgresNode_Core(t *testing.T) {
	postgresCore(t, testutil.PostgresURL(t))
}

func Test_PostgresNode_CoreOnTheConfiguredServer(t *testing.T) {
	databaseURL := os.Getenv(postgresURLEnv)
	if databaseURL == "" {
		t.Skipf("%s is not set", postgresURLEnv)
	}
	postgresCore(t, databaseURL)
}

// A step run previews a writing statement: it runs, returns its rows and keeps
// nothing (design database-step-editor-and-step-runs, A10).
func Test_PostgresNode_RollbackPreviewKeepsNothing(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	table := uniqueName()
	createTable(t, databaseURL, table)

	preview := runDatabaseFlow(t, databaseURL, pgPreview(
		"preview", "INSERT INTO "+table+" (name, age) VALUES ($1, $2) RETURNING name", []any{"Ada", 42},
		assertions(pathAssertion("$.rows[0].name", "Ada"), pathAssertion("$.rows_affected", 1)),
	))
	require.True(t, preview.result.Success, "preview failed: %s", preview.reported(t))
	assert.Equal(t, true, preview.node(t, "preview")["rolled_back"])

	failed := runDatabaseFlow(t, databaseURL, pgPreview(
		"failed", "INSERT INTO "+table+" (name, age) VALUES ($1, $2)", []any{"Grace", "not a number"},
	))
	require.False(t, failed.result.Success)

	committed := runDatabaseFlow(t, databaseURL, pgNode(
		"committed", "INSERT INTO "+table+" (name) VALUES ($1)", true, "Linus",
	))
	require.True(t, committed.result.Success, "commit failed: %s", committed.reported(t))
	assert.NotContains(t, committed.node(t, "committed"), "rolled_back", "a flow step reports no rollback")

	count := runDatabaseFlow(t, databaseURL, pgNodeWith(
		"count", "SELECT count(*)::int AS n, min(name) AS name FROM "+table, false, nil,
		assertions(pathAssertion("$.rows[0].n", 1), pathAssertion("$.rows[0].name", "Linus")),
	))
	assert.True(t, count.result.Success, "only the committed row stays: %s", count.reported(t))
}

func Test_PostgresNode_ParamIsStoredLiterally(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	table := uniqueName()
	createTable(t, databaseURL, table)
	const hostile = "'); DROP TABLE " + "t; --"

	run := runDatabaseFlow(t, databaseURL,
		pgNode("insert", "INSERT INTO "+table+" (name) VALUES ($1)", true, hostile),
		pgNodeWith("read", "SELECT name FROM "+table, false, nil,
			assertions(pathAssertion("$.rows[0].name", hostile))),
	)
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.Equal(t, hostile, run.node(t, "read")["rows"].([]any)[0].(map[string]any)["name"])
}

func Test_PostgresNode_SelectConvertsValues(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	run := runDatabaseFlow(t, databaseURL, pgNodeWith("types", `SELECT
		'6b0c1f4e-0d4b-4c0a-8c53-0b9d6ad9f3a1'::uuid AS id,
		12345678901234567890.123456789::numeric AS amount,
		9007199254740993::bigint AS big,
		'2024-03-05 10:11:12.5+00'::timestamptz AS at,
		'\x00ff'::bytea AS raw,
		'{"a":[1,{"b":null}]}'::jsonb AS doc,
		ARRAY[ARRAY[1,2],ARRAY[3,4]] AS grid,
		NULL::text AS nothing,
		$1::int AS echoed`, false, []any{7}))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	rows := run.node(t, "types")["rows"].([]any)
	row := rows[0].(map[string]any)
	assert.Equal(t, "6b0c1f4e-0d4b-4c0a-8c53-0b9d6ad9f3a1", row["id"])
	assert.Equal(t, "12345678901234567890.123456789", row["amount"])
	assert.Equal(t, "2024-03-05T10:11:12.5Z", row["at"])
	assert.Equal(t, "AP8=", row["raw"])
	assert.Equal(t, map[string]any{"a": []any{float64(1), map[string]any{"b": nil}}}, row["doc"])
	assert.Equal(t, []any{[]any{float64(1), float64(2)}, []any{float64(3), float64(4)}}, row["grid"])
	assert.Nil(t, row["nothing"])
	assert.EqualValues(t, 7, row["echoed"])
	assert.Contains(t, run.reported(t), `"big":9007199254740993`, "a bigint keeps every digit")
}

func Test_PostgresNode_ReportsTheColumnsInStatementOrder(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode(
		"cols", "SELECT 1 AS zebra, 'x'::text AS apple, now() AS zebra, NULL::date AS mango", false,
	))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.Equal(t, []any{
		map[string]any{"name": "zebra", "type": "int4"},
		map[string]any{"name": "apple", "type": "text"},
		map[string]any{"name": "zebra", "type": "timestamptz"},
		map[string]any{"name": "mango", "type": "date"},
	}, run.node(t, "cols")["columns"], "names and types keep the statement's order, duplicates included")

	none := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode("ddl", "SELECT", false))
	require.True(t, none.result.Success, "flow failed: %s", none.reported(t))
	assert.NotContains(t, none.node(t, "ddl"), "columns", "a statement with no result columns reports none")
}

func Test_PostgresNode_ReportsACharAsItsLetter(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode(
		"kinds",
		`SELECT relkind AS kind, ''::"char" AS empty, ARRAY['r','v']::"char"[] AS kinds
		FROM pg_class WHERE relname = 'pg_class'`,
		false,
	))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.Equal(t, []any{
		map[string]any{"kind": "r", "empty": "", "kinds": []any{"r", "v"}},
	}, run.node(t, "kinds")["rows"], `a "char" reads as its letter, never as its byte code`)
}

func Test_PostgresNode_KeepsTheFirstHundredRows(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode(
		"many", "SELECT g AS n FROM generate_series(1, 150) AS g", false,
	))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	reported := run.node(t, "many")
	assert.Len(t, reported["rows"], 100)
	assert.Equal(t, true, reported["rows_truncated"])
	assert.EqualValues(t, 150, reported["rows_affected"])
}

func Test_PostgresNode_TimeoutAfterSendIsAnUnknownOutcome(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	slow := pgNode("slow", "SELECT pg_sleep(5)", false)
	slow["data"].(map[string]any)["timeout_ms"] = 500
	run := runDatabaseFlow(t, databaseURL, slow)
	require.False(t, run.result.Success)
	assert.Equal(t, "DATABASE_OUTCOME_UNKNOWN", run.errorCode(t, "slow"))
	assert.Less(t, run.elapsed.Seconds(), 4.0, "the step must stop at its timeout")
}

func Test_PostgresNode_UnreachableServer(t *testing.T) {
	run := runDatabaseFlow(t, "postgres://app:never-reported@127.0.0.1:1/shop", pgNode("down", "SELECT 1", false))
	require.False(t, run.result.Success)
	assert.Equal(t, "DATABASE_UNREACHABLE", run.errorCode(t, "down"))
	assert.NotContains(t, run.reported(t), "never-reported")
}

func Test_PostgresNode_RejectsSeveralStatements(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode("two", "SELECT 1; SELECT 2", false))
	require.False(t, run.result.Success)
	assert.Equal(t, "DATABASE_STATEMENT_FAILED", run.errorCode(t, "two"))
}

func Test_PostgresNode_StatementErrorCarriesTheSQLState(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNode("bad", "SELECT * FROM echopoint_missing_table", false))
	require.False(t, run.result.Success)
	assert.Equal(t, "DATABASE_STATEMENT_FAILED", run.errorCode(t, "bad"))
	assert.Contains(t, run.node(t, "bad")["error_message"], "42P01")
}

// The URL is a secret input, so the run masks it. Neither it nor its password
// appears in any result, event or error, on success or on failure.
func Test_PostgresNode_NeverReportsTheURLOrItsPassword(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	wrongPassword := "postgres://app:wrong-password-1@" + databaseURL[len("postgres://app:"+testutil.PostgresPassword()+"@"):]

	for name, target := range map[string]string{"success": databaseURL, "authentication failure": wrongPassword} {
		t.Run(name, func(t *testing.T) {
			run := runDatabaseFlow(t, target, pgNode("probe", "SELECT 1 AS one", false))
			reported := run.reported(t)
			assert.NotContains(t, reported, target)
			assert.NotContains(t, reported, testutil.PostgresPassword())
			assert.NotContains(t, reported, "wrong-password-1")
			assert.Contains(t, reported, redact.Mask)
			assert.Equal(t, name == "success", run.result.Success)
		})
	}
}

// A secret output shorter than the redactor can match by value is withheld by
// name. The rows and the output named rows carry the same value, so it must not
// appear anywhere in what the run reports.
func Test_PostgresNode_ShortSecretOutputIsMaskedInRows(t *testing.T) {
	run := runDatabaseFlow(t, testutil.PostgresURL(t), pgNodeWith(
		"pin", "SELECT 'zq7x'::text AS pin, 'visible' AS label", false, nil,
		map[string]any{"outputs": []any{map[string]any{
			"name": "pin", "secret": true, "extractor": map[string]any{"type": "json_path", "path": "$.rows[0].pin"},
		}}},
	))
	require.True(t, run.result.Success, "flow failed: %s", run.reported(t))
	assert.NotContains(t, run.reported(t), "zq7x", "letters: digits could match a timestamp")
}

// Test_PostgresNode_StepRunReadsUpstreamValuesFromInputs runs the snapshot of
// an Echopoint step run: the one step, no edges, and the upstream values as
// runner inputs keyed by reference path. A template rooted at a step that did
// not run reads the input of its full path or of a prefix; a loop body reads
// the item bare; a secret value stays masked; the preview keeps nothing.
func Test_PostgresNode_StepRunReadsUpstreamValuesFromInputs(t *testing.T) {
	databaseURL := testutil.PostgresURL(t)
	table := uniqueName()
	createTable(t, databaseURL, table)

	step := pgPreview("save",
		"INSERT INTO "+table+" (name, age) VALUES ($1 || ' ' || $2 || ' ' || $3, $4) RETURNING name, age",
		[]any{"{{signup.email}}", "{{signup.profile.city}}", "{{user.name}}", "{{index}}"},
		assertions(pathAssertion("$.rows_affected", 1)),
	)
	inputs := map[string]any{
		databaseURLInput: databaseURL,
		"signup.email":   "garbage+steprun@nanostack.dev",
		"signup.profile": map[string]any{"city": "Montreal"},
		"user":           map[string]any{"name": "Ada"},
		"index":          2,
	}
	definition, err := json.Marshal(map[string]any{"name": "step run", "nodes": []any{step}, "edges": []any{}})
	require.NoError(t, err)
	// The runtime and the ephemeral runner allow every input key of the claim.
	parsed, err := flow.ParseFromJSONWithOptions(definition, flow.ParseOptions{
		AllowedInitialInputKeys: slices.Sorted(maps.Keys(inputs)),
	})
	require.NoError(t, err, "the runner accepts a step whose upstream steps are not in the flow")

	recorder := &reportRecorder{}
	result, runErr := runner.Run(*parsed, inputs,
		runner.WithObserver(recorder),
		runner.WithSecretInputKeys([]string{databaseURLInput, "signup.email"}),
	)
	require.NotNil(t, result, "run error: %v", runErr)
	run := databaseRun{result: result, recorder: recorder}
	require.True(t, result.Success, "step run failed: %s", run.reported(t))

	saved := run.node(t, "save")
	assert.Equal(t, true, saved["rolled_back"])
	reported := run.reported(t)
	assert.NotContains(t, reported, "garbage+steprun@nanostack.dev", "a secret value is masked in the report")
	assert.Contains(t, reported, "Montreal Ada", "the prefix key and the bare loop item resolve")

	count := runDatabaseFlow(t, databaseURL, pgNodeWith(
		"count", "SELECT count(*)::int AS n FROM "+table, false, nil,
		assertions(pathAssertion("$.rows[0].n", 0)),
	))
	assert.True(t, count.result.Success, "the preview kept nothing: %s", count.reported(t))
}
