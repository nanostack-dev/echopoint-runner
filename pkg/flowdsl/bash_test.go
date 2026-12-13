package flowdsl_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const bashYAML = `
name: seed-and-check
nodes:
  signup:
    request:
      method: post
      url: https://api.example/users
    outputs:
      id: $.id
    next: seed
  seed:
    bash:
      command: |
        ./seed.sh "$USER_ID"
        echo done
      env:
        USER_ID: "{{signup.id}}"
        MODE: fast
      timeout_ms: 120000
    expect: ["$.exit_code equals 0"]
    outputs:
      last: $.stdout
    next: report
  report:
    request:
      method: post
      url: "https://api.example/report/{{seed.exit_code}}"
      body:
        out: "{{seed.stdout}}"
        last: "{{seed.last}}"
`

func TestBashNodeCompilesToTheStoredShape(t *testing.T) {
	nodes := databaseNodes(t, bashYAML)
	got, err := json.Marshal(nodes["seed"])
	if err != nil {
		t.Fatal(err)
	}
	want := `{"assertions":[{"extractor_data":{"path":"$.exit_code"},"extractor_type":"json_path",` +
		`"operator_data":{"value":"0"},"operator_type":"equals"}],` +
		`"data":{"command":"./seed.sh \"$USER_ID\"\necho done\n","env":{"MODE":"fast","USER_ID":"{{signup.id}}"},` +
		`"timeout_ms":120000},"display_name":"seed","id":"seed",` +
		`"outputs":[{"extractor":{"path":"$.stdout","type":"json_path"},"name":"last"}],` +
		`"run_when":"on_success","type":"bash"}`
	if string(got) != want {
		t.Errorf("bash wire JSON:\n got %s\nwant %s", got, want)
	}
}

func TestBashNodeRoundTrip(t *testing.T) {
	for _, src := range []string{bashYAML, "name: minimal\nnodes:\n  sh:\n    bash:\n      command: echo hi\n"} {
		out := compileOne(t, src)
		if errs := out.Errors(); len(errs) > 0 {
			t.Fatalf("compile: %s", joinDiags(errs))
		}
		raw, err := json.Marshal(out.Flows[0].Request)
		if err != nil {
			t.Fatal(err)
		}
		assertRoundTrip(t, storedJSON(t, raw))
	}
}

func TestBashNodeReferencesResolve(t *testing.T) {
	good := compileOne(t, bashYAML)
	if errs := good.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	for name, src := range map[string]string{
		"unknown output": `
name: refs
nodes:
  sh:
    bash:
      command: echo hi
    next: use
  use:
    request:
      method: get
      url: "https://x.example/{{sh.rows}}"
`,
		"env reads an unknown node": `
name: refs
nodes:
  sh:
    bash:
      command: echo "$X"
      env:
        X: "{{nowhere.id}}"
`,
	} {
		if len(compileOne(t, src).Errors()) == 0 {
			t.Errorf("%s: want a reference error", name)
		}
	}
}

func TestBashNodeErrors(t *testing.T) {
	tests := []struct {
		name string
		node string
		want string
	}{
		{"command required", "bash:\n      timeout_ms: 5", "needs command"},
		{"template in the command", "bash:\n      command: \"echo {{x}}\"", "pass values in env"},
		{"command too long", "bash:\n      command: " + strings.Repeat("a", 64<<10+1), "must not exceed 65536"},
		{"lowercase env key", "bash:\n      command: env\n      env:\n        name: x", "must match"},
		{"reserved env key", "bash:\n      command: env\n      env:\n        PATH: /tmp", "reserved"},
		{"loader env key", "bash:\n      command: env\n      env:\n        LD_PRELOAD: x", "reserved"},
		{"env value not a string", "bash:\n      command: env\n      env:\n        PORT: 8080", "must be a string"},
		{"env not a map", "bash:\n      command: env\n      env: [A]", "must be a map"},
		{"timeout zero", "bash:\n      command: env\n      timeout_ms: 0", "greater than 0"},
		{"timeout too long", "bash:\n      command: env\n      timeout_ms: 600001", "must not exceed 600000"},
		{"unknown field", "bash:\n      command: env\n      url: x", "unknown field"},
		{"status check", "bash:\n      command: env\n    expect:\n      status: 200", "a bash step has no status"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := compileOne(t, "name: bad\nnodes:\n  sh:\n    "+tt.node+"\n")
			errs := joinDiags(out.Errors())
			if !strings.Contains(errs, tt.want) {
				t.Errorf("want %q in:\n%s", tt.want, errs)
			}
		})
	}
}
