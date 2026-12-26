package flowdsl_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

const browserYAML = `
name: buy-a-plan
nodes:
  signup:
    request:
      method: post
      url: https://api.example/users
    outputs:
      email: $.email
    next: checkout
  checkout:
    browser:
      base_url: https://shop.example
      viewport: 1280x720
      timeout_ms: 90000
      steps:
        - goto: /login
        - fill: textbox "Email"
          value: "{{signup.email}}"
        - click: button "Sign in"
        - expect: page
          url: /dashboard
        - upload: {label: Invoice}
          files: [invoice]
        - read: {testid: order-id}
          save_as: order
        - expect: status
          contains: Order {{steps.order}} is paid
          timeout_ms: 20000
        - screenshot: paid
      files:
        invoice:
          filename: invoice.txt
          content: "for {{signup.email}}"
    expect: ["$.title equals Paid"]
    next: report
  report:
    request:
      method: post
      url: "https://api.example/report/{{checkout.values.order}}"
      body:
        title: "{{checkout.title}}"
`

func TestBrowserNodeCompilesToTheStoredShape(t *testing.T) {
	nodes := databaseNodes(t, browserYAML)
	encoded, err := json.Marshal(nodes["checkout"])
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Type string
		Data json.RawMessage
	}
	if err = json.Unmarshal(encoded, &got); err != nil {
		t.Fatal(err)
	}
	want := `{"base_url":"https://shop.example",` +
		`"files":{"invoice":{"content":"for {{signup.email}}","filename":"invoice.txt"}},` +
		`"steps":[{"goto":"/login"},{"fill":{"name":"Email","role":"textbox"},"value":"{{signup.email}}"},` +
		`{"click":{"name":"Sign in","role":"button"}},{"expect":"page","url":"/dashboard"},` +
		`{"files":["invoice"],"upload":{"label":"Invoice"}},{"read":{"testid":"order-id"},"save_as":"order"},` +
		`{"contains":"Order {{steps.order}} is paid","expect":{"role":"status"},"timeout_ms":20000},` +
		`{"screenshot":"paid"}],"timeout_ms":90000,"viewport":"1280x720"}`
	if got.Type != "browser" || string(got.Data) != want {
		t.Errorf("browser wire JSON:\n got %s\nwant %s", got.Data, want)
	}
}

func TestBrowserNodeRoundTrip(t *testing.T) {
	for _, src := range []string{
		browserYAML,
		"name: minimal\nnodes:\n  ui:\n    browser:\n      steps:\n        - goto: https://example.com\n",
	} {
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

func TestBrowserNodeErrors(t *testing.T) {
	const goTo = "\n      steps:\n        - goto: https://example.com"
	pictures := ""
	for i := range 8 {
		pictures += fmt.Sprintf("\n        - screenshot: page-%d", i)
	}
	for _, tt := range []struct{ name, body, want string }{
		{"steps required", "browser:\n      timeout_ms: 5", "needs steps"},
		{"no steps", "browser:\n      steps: []", "step"},
		{"unknown verb", "browser:\n      steps:\n        - clik: button", "clik"},
		{"unknown role", "browser:\n      steps:\n        - click: buton \"Pay\"", "buton"},
		{"a local file", "browser:\n      steps:\n        - goto: file:///etc/passwd", "http"},
		{"a value that no step reads",
			"browser:\n      steps:\n        - goto: https://example.com/{{steps.order}}", "order"},
		{"a reference to nothing", "browser:\n      steps:\n        - goto: https://example.com/{{nobody.id}}", "nobody"},
		{"a name", "browser:\n      name: x" + goTo, "does not take name"},
		{"inputs", "browser:\n      inputs: [a]" + goTo, "does not take inputs"},
		{"a browser", "browser:\n      browser: firefox" + goTo, "does not take browser: the steps run in Chromium"},
		{"too many pictures", "browser:\n      steps:" + pictures, "8 screenshot steps, at most 7"},
		{"too much text", "browser:\n      steps:" + strings.Repeat(
			"\n        - fill: textbox \"Note\"\n          value: "+strings.Repeat("x", 400<<10), 3), "larger than 1 MiB"},
		{"unknown field", "browser:\n      selector: x" + goTo, "selector"},
		{"timeout too long", "browser:\n      timeout_ms: 600001" + goTo, "must not exceed 600000"},
		{"huge viewport", "browser:\n      viewport: 5000x5000" + goTo, "4096"},
		{"an unknown upload",
			"browser:\n      steps:\n        - upload: {label: A}\n          files: [a]", "not in files"},
		{"a filename with a path",
			"browser:\n      files: {a: {filename: ../a, content: x}}" + goTo, "without a path"},
		{"a file without content", "browser:\n      files: {a: {filename: a}}" + goTo, "needs content"},
		{"broken base64",
			"browser:\n      files: {a: {filename: a, content: \"?\", encoding: base64}}" + goTo, "not valid base64"},
		{"status check", "browser:" + goTo + "\n    expect:\n      status: 200", "a browser step has no status"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := compileOne(t, "name: x\nnodes:\n  ui:\n    "+tt.body+"\n")
			if text := joinDiags(out.Errors()); !strings.Contains(text, tt.want) {
				t.Errorf("got %q, want %q", text, tt.want)
			}
		})
	}
}

func TestBrowserNodeReportsTheLineOfTheStep(t *testing.T) {
	out := compileOne(t, "name: x\nnodes:\n  ui:\n    browser:\n      steps:\n"+
		"        - goto: https://example.com\n        - click: button \"Pay\"\n          optionnal: true\n")
	errs := out.Errors()
	if len(errs) != 1 || errs[0].Line != 8 {
		t.Errorf("got %+v, want one error on line 8", errs)
	}
}

// A browser step may carry a comment, as in a file of saltimbanque itself: the reader of
// the steps gets the whole flow file, because only that shows what is a comment.
func TestBrowserStepsTakeComments(t *testing.T) {
	source := "name: comments\nnodes:\n  ui:\n    browser:\n      steps:\n" +
		"        - goto: https://example.com # the start page\n" +
		"        - click: button \"Save\" # saves the form\n"
	out := compileOne(t, source)
	if errs := out.Errors(); len(errs) > 0 || len(out.Flows) != 1 {
		t.Fatalf("got %d flows: %s", len(out.Flows), joinDiags(errs))
	}
}
