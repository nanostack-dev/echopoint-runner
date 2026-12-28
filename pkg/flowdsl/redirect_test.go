package flowdsl_test

import (
	"encoding/json"
	"strings"
	"testing"
)

const redirectYAML = `
name: redirects
nodes:
  call:
    request:
      method: GET
      url: https://api.example/start
      follow_redirects: FOLLOW
    next: charge
  charge:
    integration:
      id: stripe
      operation: customer.create
      follow_redirects: FOLLOW
    next: watch
  watch:
    sse:
      url: https://api.example/events
      follow_redirects: FOLLOW
`

func TestFollowRedirectsReachesTheStoredNodeAndComesBack(t *testing.T) {
	for value, want := range map[string]bool{"true": true, "false": false} {
		out := compileOne(t, strings.ReplaceAll(redirectYAML, "FOLLOW", value))
		if len(out.Errors()) != 0 {
			t.Fatalf("errors: %s", joinDiags(out.Errors()))
		}
		for _, id := range []string{"call", "charge", "watch"} {
			data := object(t, nodeByID(t, out.Flows[0].Request, id), "data")
			if data["follow_redirects"] != want {
				t.Errorf("%s: follow_redirects: %s gives %v", id, value, data["follow_redirects"])
			}
		}
		raw, err := json.Marshal(out.Flows[0].Request)
		if err != nil {
			t.Fatal(err)
		}
		assertRoundTrip(t, storedJSON(t, raw))
	}
}

func TestAFileWithoutFollowRedirectsStoresNone(t *testing.T) {
	out := compileOne(t, strings.ReplaceAll(redirectYAML, "      follow_redirects: FOLLOW\n", ""))
	if len(out.Errors()) != 0 {
		t.Fatalf("errors: %s", joinDiags(out.Errors()))
	}
	for _, id := range []string{"call", "charge", "watch"} {
		if value, set := object(t, nodeByID(t, out.Flows[0].Request, id), "data")["follow_redirects"]; set {
			t.Errorf("%s: follow_redirects is %v", id, value)
		}
	}
}

func TestFollowRedirectsMustBeABoolean(t *testing.T) {
	out := compileOne(t, strings.ReplaceAll(redirectYAML, "FOLLOW", "sometimes"))
	got := joinDiags(out.Errors())
	for _, id := range []string{"call", "charge", "watch"} {
		if !strings.Contains(got, `node "`+id+`" follow_redirects must be true or false`) {
			t.Errorf("diagnostics: %s", got)
		}
	}
}

func TestAnEventTakesNoFollowRedirects(t *testing.T) {
	out := compileOne(t, `
name: event
nodes:
  paid:
    integration:
      id: stripe
      event: invoice.paid
      follow_redirects: true
`)
	if got := joinDiags(out.Errors()); !strings.Contains(got, `unknown field "follow_redirects"`) {
		t.Fatalf("diagnostics: %s", got)
	}
}
