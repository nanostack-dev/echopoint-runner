package flowdsl_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl"
)

const databaseYAML = `
name: signup-records
nodes:
  save:
    postgres:
      statement: INSERT INTO users (email) VALUES ($1) RETURNING id
      params: ["{{$email}}"]
      timeout_ms: 5000
    expect: ["$.rows_affected equals 1"]
    outputs:
      id: $.rows[0].id
    next: cache
  cache:
    redis:
      database: valkey
      command: SET
      args: ["user:{{save.id}}", "{{$email}}"]
    expect: ["$.reply equals OK"]
    next: stored
  stored:
    postgres:
      database: neon
      statement: SELECT count(*) AS n FROM users WHERE id = $1
      params: ["{{save.id}}"]
    expect: ["$.rows[0].n equals 1"]
`

func databaseNodes(t *testing.T, src string) map[string]map[string]any {
	t.Helper()
	out := compileOne(t, src)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	raw, err := json.Marshal(out.Flows[0].Request.FlowDefinition)
	if err != nil {
		t.Fatal(err)
	}
	var def struct {
		Nodes []map[string]any `json:"nodes"`
	}
	if err := json.Unmarshal(raw, &def); err != nil {
		t.Fatal(err)
	}
	nodes := map[string]map[string]any{}
	for _, n := range def.Nodes {
		nodes[n["id"].(string)] = n
	}
	return nodes
}

func TestDatabaseNodesCompileToTheStoredShape(t *testing.T) {
	nodes := databaseNodes(t, databaseYAML)

	save := nodes["save"]
	if save["type"] != "postgres" {
		t.Fatalf("save: %v", save)
	}
	data, _ := save["data"].(map[string]any)
	integ, _ := data["integration"].(map[string]any)
	if data["statement"] != "INSERT INTO users (email) VALUES ($1) RETURNING id" ||
		data["timeout_ms"] != float64(5000) || integ["id"] != "postgres" || len(integ) != 1 {
		t.Errorf("postgres data: %v", data)
	}
	if params, _ := data["params"].([]any); len(params) != 1 || params[0] != "{{$email}}" {
		t.Errorf("params: %v", data["params"])
	}
	for _, filled := range []string{"url", "writes_allowed"} {
		if _, present := data[filled]; present {
			t.Errorf("data carries %s, which launch fills", filled)
		}
	}

	cache := nodes["cache"]
	cacheData, _ := cache["data"].(map[string]any)
	cacheInteg, _ := cacheData["integration"].(map[string]any)
	if cache["type"] != "redis" || cacheData["command"] != "SET" || cacheInteg["id"] != "valkey" {
		t.Errorf("redis node: %v", cache)
	}
	if args, _ := cacheData["args"].([]any); len(args) != 2 || args[0] != "user:{{save.id}}" {
		t.Errorf("args: %v", cacheData["args"])
	}
	storedInteg, _ := nodes["stored"]["data"].(map[string]any)["integration"].(map[string]any)
	if storedInteg["id"] != "neon" {
		t.Errorf("database package: %v", storedInteg)
	}
}

// The wire JSON of the example's postgres and redis nodes, for the API contract.
func TestDatabaseNodeWireJSON(t *testing.T) {
	nodes := databaseNodes(t, databaseYAML)
	for id, want := range map[string]string{
		"save": `{"assertions":[{"extractor_data":{"path":"$.rows_affected"},"extractor_type":"json_path",` +
			`"operator_data":{"value":"1"},"operator_type":"equals"}],` +
			`"data":{"integration":{"id":"postgres"},"params":["{{$email}}"],` +
			`"statement":"INSERT INTO users (email) VALUES ($1) RETURNING id","timeout_ms":5000},` +
			`"display_name":"save","id":"save","outputs":[{"extractor":{"path":"$.rows[0].id","type":"json_path"},` +
			`"name":"id"}],"run_when":"on_success","type":"postgres"}`,
		"cache": `{"assertions":[{"extractor_data":{"path":"$.reply"},"extractor_type":"json_path",` +
			`"operator_data":{"value":"OK"},"operator_type":"equals"}],` +
			`"data":{"args":["user:{{save.id}}","{{$email}}"],"command":"SET","integration":{"id":"valkey"}},` +
			`"display_name":"cache","id":"cache","run_when":"on_success","type":"redis"}`,
	} {
		got, err := json.Marshal(nodes[id])
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Errorf("%s wire JSON:\n got %s\nwant %s", id, got, want)
		}
	}
}

func TestDatabaseNodesRoundTrip(t *testing.T) {
	out := compileOne(t, databaseYAML)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	raw, err := json.Marshal(out.Flows[0].Request)
	if err != nil {
		t.Fatal(err)
	}
	assertRoundTrip(t, storedJSON(t, raw))
}

func TestDatabaseNodesDecompileWithoutTheDefaultPackage(t *testing.T) {
	out := compileOne(t, `
name: defaults
nodes:
  save:
    postgres:
      database: postgres
      statement: SELECT 1
    next: cache
  cache:
    redis:
      database: redis
      command: PING
`)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	raw, err := json.Marshal(out.Flows[0].Request)
	if err != nil {
		t.Fatal(err)
	}
	flow, err := storedFlow(storedJSON(t, raw))
	if err != nil {
		t.Fatal(err)
	}
	file, err := flowdsl.Decompile(flow)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(file), "database:") {
		t.Errorf("the default package is written in the file:\n%s", file)
	}
}

func TestDatabaseNodeReferencesResolve(t *testing.T) {
	good := compileOne(t, `
name: refs
nodes:
  save:
    postgres:
      statement: SELECT 1
    next: use
  use:
    request:
      method: get
      url: "https://x.example/{{save.rows_affected}}/{{save.command}}/{{save.rows_truncated}}/{{save.rows}}"
`)
	if errs := good.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	bad := compileOne(t, `
name: refs
nodes:
  cache:
    redis:
      command: GET
      args: [k]
    next: use
  use:
    request:
      method: get
      url: "https://x.example/{{cache.rows}}"
`)
	if len(bad.Errors()) == 0 {
		t.Fatal("a redis node has no rows output")
	}
}

func TestDatabaseNodeErrors(t *testing.T) {
	tests := []struct {
		name string
		node string
		want string
	}{
		{"statement required", "postgres:\n      params: [1]", `needs statement`},
		{"command required", "redis:\n      args: [k]", `needs command`},
		{
			"template in a quoted name",
			"postgres:\n      statement: SELECT * FROM \"{{x}}\"",
			"a quoted name cannot hold a template",
		},
		{"inline values with params", "postgres:\n      statement: SELECT {{x}}\n      params: [1]", "not both"},
		{"placeholders with inline values", "postgres:\n      statement: SELECT $1, {{x}}", "mixes $n"},
		{"template in the command", "redis:\n      command: \"GET {{x}}\"", "pass values in args"},
		{
			"url is filled by launch",
			"postgres:\n      statement: SELECT 1\n      url: x",
			"launch fills them from the database connection",
		},
		{
			"writes_allowed is filled by launch",
			"redis:\n      command: GET\n      writes_allowed: true",
			"launch fills them from the database connection",
		},
		{"timeout zero", "postgres:\n      statement: SELECT 1\n      timeout_ms: 0", "greater than 0"},
		{"timeout too long", "redis:\n      command: GET\n      timeout_ms: 60001", "must not exceed 60000"},
		{"params not a list", "postgres:\n      statement: SELECT 1\n      params: x", "params must be a list"},
		{"empty database", "postgres:\n      statement: SELECT 1\n      database: \"\"", "database must name"},
		{"unknown field", "postgres:\n      statement: SELECT 1\n      method: get", "unknown field"},
		{
			"status check",
			"postgres:\n      statement: SELECT 1\n    expect:\n      status: 200",
			"a database step has no status",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := compileOne(t, "name: bad\nnodes:\n  db:\n    "+tt.node+"\n")
			errs := joinDiags(out.Errors())
			if !strings.Contains(errs, tt.want) {
				t.Errorf("want %q in:\n%s", tt.want, errs)
			}
		})
	}
}

const inlineYAML = `
name: inline-records
nodes:
  signup:
    request:
      method: post
      url: https://api.example/users
    outputs:
      id: $.id
    next: save
  save:
    postgres:
      statement: |-
        INSERT INTO accounts (id, email, note)
        VALUES ({{signup.id}}, {{$email}}, 'from {{signup.id}}') RETURNING id
    expect: ["$.rows_affected equals 1"]
`

func TestInlineStatementIsStoredAsWritten(t *testing.T) {
	nodes := databaseNodes(t, inlineYAML)
	data, _ := nodes["save"]["data"].(map[string]any)
	want := "INSERT INTO accounts (id, email, note)\nVALUES ({{signup.id}}, {{$email}}, 'from {{signup.id}}') RETURNING id"
	if data["statement"] != want {
		t.Errorf("statement %q, want %q", data["statement"], want)
	}
	if _, ok := data["params"]; ok {
		t.Errorf("an inline statement stores no params: %v", data["params"])
	}
}

func TestInlineStatementRoundTrips(t *testing.T) {
	out := compileOne(t, inlineYAML)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	raw, err := json.Marshal(out.Flows[0].Request)
	if err != nil {
		t.Fatal(err)
	}
	assertRoundTrip(t, storedJSON(t, raw))
}

func TestInlineStatementReferencesAreChecked(t *testing.T) {
	bad := compileOne(t, `
name: refs
nodes:
  save:
    postgres:
      statement: SELECT {{nobody.id}}
`)
	if !strings.Contains(joinDiags(bad.Errors()), "nobody") {
		t.Fatalf("an unknown reference in an inline statement must be reported: %s", joinDiags(bad.Errors()))
	}
}
