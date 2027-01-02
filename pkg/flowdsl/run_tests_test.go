package flowdsl_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl"
	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"
)

const runTestsYAML = `
name: deploy-anchor
role: automation
tags: [anchor]
nodes:
  deploy:
    request:
      method: post
      url: https://ci.example/deploy
    next: tests
  tests:
    run_tests:
      tags: [anchor, smoke]
      tag_match_mode: all
      flow_ids: [0b9bd4a5-0d8b-4f19-9a3c-0a6c6d0c5a01]
      workspace_id: ws_tests
      environment_key: dev
      runner_type: self_hosted
      parallel: 5
      min_tests: 2
      on_failure: stop
      timeout_ms: 900000
    expect: ["$.total equals 12"]
    outputs:
      first: $.tests[0].flow_name
    next: report
  report:
    request:
      method: post
      url: "https://chat.example/{{tests.passed}}/{{tests.total}}/{{tests.failed}}"
      body:
        first: "{{tests.first}}"
        status: "{{tests.tests.0.status}}"
    run_when: always
`

const fewestRunTestsYAML = "name: smoke\nrole: automation\nnodes:\n  tests:\n    run_tests: {tags: [smoke]}\n"

func TestRunTestsCompilesToTheStoredShape(t *testing.T) {
	out := compileOne(t, runTestsYAML)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	if role := out.Flows[0].Request.Role; role == nil || *role != wire.FlowRoleAutomation {
		t.Fatalf("role: %v", role)
	}
	for src, want := range map[string]string{
		runTestsYAML: `{"environment_key":"dev","flow_ids":["0b9bd4a5-0d8b-4f19-9a3c-0a6c6d0c5a01"],"min_tests":2,` +
			`"on_failure":"stop","parallel":5,"runner_type":"self_hosted","tag_match_mode":"all",` +
			`"tags":["anchor","smoke"],"timeout_ms":900000,"workspace_id":"ws_tests"}`,
		fewestRunTestsYAML: `{"tags":["smoke"]}`, // Echopoint owns the defaults.
	} {
		node := databaseNodes(t, src)["tests"]
		got, err := json.Marshal(node["data"])
		if err != nil {
			t.Fatal(err)
		}
		if node["type"] != "run_tests" || string(got) != want {
			t.Errorf("run_tests wire JSON:\n got %s\nwant %s", got, want)
		}
	}
}

func TestRunTestsRoundTrip(t *testing.T) {
	for _, src := range []string{runTestsYAML, fewestRunTestsYAML} {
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

func TestRunTestsDiagnostics(t *testing.T) {
	ids := strings.Repeat("0b9bd4a5-0d8b-4f19-9a3c-0a6c6d0c5a01, ", 201)
	tests := []struct{ name, step, want string }{
		{"nothing chosen", "run_tests: {parallel: 2}", "needs tags or flow_ids"},
		{"empty choice", "run_tests: {tags: [], flow_ids: []}", "needs tags or flow_ids"},
		{"bad tag", "run_tests: {tags: [has space]}", `tag "has space" is invalid`},
		{"bad flow id", "run_tests: {flow_ids: [login]}", `"login" is not a flow id`},
		{"too many flows", "run_tests: {flow_ids: [" + ids + "]}", "at most 200 flow_ids, got 201"},
		{"bad match mode", "run_tests: {tags: [a], tag_match_mode: some}", "tag_match_mode must be any or all"},
		{"bad runner", "run_tests: {tags: [a], runner_type: ephemeral}", "runner_type must be cloud or self_hosted"},
		{"bad on_failure", "run_tests: {tags: [a], on_failure: retry}", "on_failure must be run_all or stop"},
		{"parallel", "run_tests: {tags: [a], parallel: 51}", "parallel must not exceed 50"},
		{"no minimum", "run_tests: {tags: [a], min_tests: 0}", "min_tests must be a number greater than 0"},
		{"short timeout", "run_tests: {tags: [a], timeout_ms: 999}", "timeout_ms must be between 1000 and 3600000"},
		{"long timeout", "run_tests: {tags: [a], timeout_ms: 3600001}", "timeout_ms must be between 1000 and 3600000"},
		{"unknown field", "run_tests: {tags: [a], tag: b}", `unknown field "tag"`},
		{"status check", "run_tests: {tags: [a]}\n    expect: [\"status: 200\"]", "the step has no status"},
		{"in a loop", "loop:\n      items: [1]\n      nodes:\n        inner:\n          run_tests: {tags: [a]}",
			"run_tests is not allowed inside a loop or poll body"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := compileOne(t, "name: x\nrole: automation\nnodes:\n  tests:\n    "+tt.step+"\n").Errors()
			if !strings.Contains(joinDiags(errs), tt.want) {
				t.Errorf("want %q, got %s", tt.want, joinDiags(errs))
			}
		})
	}
	bad := compileOne(t, strings.Replace(runTestsYAML, "tests.passed", "tests.skipped", 1)).Errors()
	if !strings.Contains(joinDiags(bad), `does not declare output "skipped"`) {
		t.Errorf("an unknown output must be reported: %s", joinDiags(bad))
	}
}

func TestOnlyAnAutomationRunsTests(t *testing.T) {
	for _, role := range []string{"", "role: test\n", "role: function\n"} {
		errs := compileOne(t, strings.Replace(fewestRunTestsYAML, "role: automation\n", role, 1)).Errors()
		if len(errs) != 1 || !strings.Contains(errs[0].Message, "write role: automation") || errs[0].Line == 0 {
			t.Errorf("%q: %s", role, joinDiags(errs))
		}
	}
}

func TestAModuleCallsOnlyAFunction(t *testing.T) {
	for role, refused := range map[string]bool{"function": false, "test": true, "automation": true, "": true} {
		t.Run("role "+role, func(t *testing.T) {
			root := t.TempDir()
			header := "name: callee\nid: 0b9bd4a5-0d8b-4f19-9a3c-0a6c6d0c5a01\n"
			if role != "" {
				header += "role: " + role + "\n"
			}
			writeFlow(t, root, "callee.flow.yaml", header+"nodes:\n  wait:\n    delay: 10\n")
			writeFlow(t, root, "caller.flow.yaml", "name: caller\nnodes:\n  call:\n    module: callee\n")
			out, err := flowdsl.CompileDir(root)
			if err != nil {
				t.Fatal(err)
			}
			got := strings.Contains(joinDiags(out.Errors()), `module "callee" is not a function`)
			if got != refused || (!refused && len(out.Errors()) > 0) {
				t.Errorf("refused %v: %s", got, joinDiags(out.Errors()))
			}
		})
	}
}
