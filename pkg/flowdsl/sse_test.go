package flowdsl_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const quietStreamYAML = `
name: quiet stream
nodes:
  watch:
    sse:
      url: https://api.example/events
      timeout_ms: 5000
      allow_no_events: ALLOW
    expect: ["$.type not_equals error"]
`

func TestSSEAllowNoEventsReachesTheStoredNode(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "false": false} {
		out := compileOne(t, strings.Replace(quietStreamYAML, "ALLOW", value, 1))
		if len(out.Errors()) != 0 {
			t.Fatalf("errors: %s", joinDiags(out.Errors()))
		}
		data := object(t, nodeByID(t, out.Flows[0].Request, "watch"), "data")
		if data["allow_no_events"] != want {
			t.Errorf("allow_no_events: %s gives %v", value, data["allow_no_events"])
		}
		raw, err := json.Marshal(out.Flows[0].Request)
		if err != nil {
			t.Fatal(err)
		}
		assertRoundTrip(t, storedJSON(t, raw))
	}
}

func TestSSEAllowNoEventsMustBeABoolean(t *testing.T) {
	out := compileOne(t, strings.Replace(quietStreamYAML, "ALLOW", "sometimes", 1))
	if got := joinDiags(out.Errors()); !strings.Contains(got, `node "watch" allow_no_events must be true or false`) {
		t.Fatalf("diagnostics: %s", got)
	}
}
