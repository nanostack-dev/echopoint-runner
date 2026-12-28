package flowdsl_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl"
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

// Every key that saltimbanque v0.2.0 adds, with texts that YAML could read as something else.
const browserSettingsYAML = `
name: web-app
inputs: [site_password, product]
nodes:
  shop:
    browser:
      base_url: https://staging.shop.example
      device: iPhone 15 landscape
      locale: fr-CA
      timezone: America/Montreal
      color_scheme: no-preference
      geolocation: {latitude: 45.5, longitude: -73.57}
      permissions: [clipboard-write, notifications]
      clock: 2026-12-24T09:00:00-05:00
      http_credentials: {username: "ada: #1", password: "{{site_password}}", origin: https://login.example}
      mocks:
        - url: "**/api/stock/{a,b}"
          json: {id: 12345678901234567890, name: "{{product}}", price: 1.50, left: null, "on": ["007", 007x, true, ""]}
          headers: {X-Total: 3, X-Note: "a: b # c"}
        - {url: /api/note, method: POST, status: 201, body: "line one\n  - line two\n", content_type: text/csv, times: 2}
        - {url: "**/slow", delay: 1.5s}
        - {url: "**/ads/**", abort: true}
      overlays:
        - when: dialog "Cookies"
          click: button "Reject all"
        - when: {text: "Offer: 5 # today"}
          click: {role: button, name: {matches: '^(No|Later)$'}}
          frame: [{title: Ads}, {css: "iframe[name=inner]"}]
      steps:
        - goto: /
          responds: {url: "**/api/stock/a", status: 200}
        - clock: {fast_forward: 1h30m}
        - clock: {pause_at: 2026-12-24T12:00:00Z}
        - clock: {resume: true}
        - go: back
        - go: forward
        - drag: {text: Card}
          to: {role: region, name: Archive}
          within: row "Ada"
        - drag: slider "Price"
          by: {x: -120, y: 0.5}
          dialog: dismiss
        - mock: {url: "**/api/pay", json: [{ok: false}]}
        - press: Enter
          responds: {url: /api/pay, method: POST}
        - expect: page
          aria: |
            - heading "Your cart" [level=1]
            - list:
                - /children: equal
                - listitem: /^{{product}} \d+ g$/
        - expect: list
          aria: '- listitem: "a: b"'
`

func TestBrowserSettingsKeepTheirMeaning(t *testing.T) {
	out := compileOne(t, browserSettingsYAML)
	if errs := out.Errors(); len(errs) > 0 {
		t.Fatalf("compile: %s", joinDiags(errs))
	}
	raw, err := json.Marshal(out.Flows[0].Request)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"device":"iPhone 15 landscape"`, `"color_scheme":"no-preference"`, `"clock":"2026-12-24T09:00:00-05:00"`,
		`"geolocation":{"latitude":45.5,"longitude":-73.57}`, `"permissions":["clipboard-write","notifications"]`,
		`"http_credentials":{"origin":"https://login.example","password":"{{site_password}}","username":"ada: #1"}`,
		`"json":{"id":12345678901234567890,"left":null,"name":"{{product}}","on":["007","007x",true,""],"price":1.50}`,
		`{"abort":true,"url":"**/ads/**"}`, `"delay":"1.5s"`, `"frame":[{"title":"Ads"},{"css":"iframe[name=inner]"}]`,
		`{"clock":{"pause_at":"2026-12-24T12:00:00Z"}}`, `"by":{"x":-120,"y":0.5}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the stored flow has no %s:\n%s", want, raw)
		}
	}
	// The stored flow, read as Echopoint gives it back, writes a file that compiles to the
	// same flow, to the last digit.
	const withID = `{"id":"44444444-4444-4444-8444-444444444444",`
	flow, err := storedFlow([]byte(strings.Replace(string(raw), "{", withID, 1)))
	if err != nil {
		t.Fatal(err)
	}
	file, err := flowdsl.Decompile(flow)
	if err != nil {
		t.Fatal(err)
	}
	again := compileOne(t, string(file))
	if errs := again.Errors(); len(errs) > 0 {
		t.Fatalf("compile the written file: %s\n%s", joinDiags(errs), file)
	}
	second, err := json.Marshal(again.Flows[0].Request.FlowDefinition)
	if err != nil {
		t.Fatal(err)
	}
	first, err := json.Marshal(out.Flows[0].Request.FlowDefinition)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Errorf("the flow has changed:\n%s\n%s\n%s", first, second, file)
	}
}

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
		{"an unknown device", "browser:\n      device: Pixel 700" + goTo, "Pixel 700"},
		{"the camera of the host", "browser:\n      permissions: [camera]" + goTo, `permission "camera" is not one of`},
		{"the position of the host", "browser:\n      permissions: [geolocation]" + goTo, "needs the position"},
		{"a password in the file",
			"browser:\n      http_credentials: {username: ada, password: hunter2}" + goTo, "name of an input"},
		{"a password that nothing gives",
			"browser:\n      http_credentials: {username: ada, password: \"{{nobody.id}}\"}" + goTo, "nobody"},
		{"a mock that names nothing",
			"browser:\n      mocks: [{url: \"**/a\", json: {id: \"{{nobody.id}}\"}}]" + goTo, "nobody"},
		{"a mock that is a script",
			"browser:\n      mocks: [{url: \"**/a\", body: x, content_type: text/javascript}]" + goTo, "page or a script"},
		{"too many mocks", "browser:\n      mocks:" + strings.Repeat("\n        - {url: \"**/a\", abort: true}", 50) + goTo +
			"\n        - mock: {url: \"**/a\", abort: true}", "51 mocks, at most 50"},
		{"an unknown upload",
			"browser:\n      steps:\n        - upload: {label: A}\n          files: [a]", "not in files"},
		{"a filename with a path",
			"browser:\n      files: {a: {filename: ../a, content: x}}" + goTo, "without a path"},
		{"a file without content", "browser:\n      files: {a: {filename: a}}" + goTo, "needs content"},
		{"broken base64",
			"browser:\n      files: {a: {filename: a, content: \"?\", encoding: base64}}" + goTo, "not valid base64"},
		{"a video of another format", "browser:\n      video: {format: webm}" + goTo, "use one of mp4, gif"},
		{"a video with an unknown key", "browser:\n      video: {bitrate: 5}" + goTo, "quality"},
		{"a video of too many pictures", "browser:\n      video: {format: gif, fps: 60}" + goTo, "at most 50"},
		{"a wrong key for the errors to allow", "browser:\n      fail_on_page_errors: {ignore: [x]}" + goTo, "allow"},
		{"a text for the errors of a page", "browser:\n      fail_on_page_errors: \"yes\"" + goTo, "write true"},
		{"an error to allow that nothing gives",
			"browser:\n      fail_on_page_errors: {allow: [\"{{nobody.id}}\"]}" + goTo, "nobody"},
		{"another way than back and forward", "browser:" + goTo + "\n        - go: home", "back, forward"},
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

// Each of these settings has one spelling in the flow file, and the stored flow keeps it.
func TestBrowserSettingsThatCanBeTrue(t *testing.T) {
	for _, tt := range []struct{ written, stored, again string }{
		{"fail_on_page_errors: true", `"fail_on_page_errors":{}`, "fail_on_page_errors: true"},
		{"fail_on_page_errors: {}", `"fail_on_page_errors":{}`, "fail_on_page_errors: true"},
		{"fail_on_page_errors: false", "", ""},
		{`fail_on_page_errors: {allow: ["TypeError: x is null", {contains: hydrated}, {matches: ^Chunk}]}`,
			`"fail_on_page_errors":{"allow":["TypeError: x is null",{"contains":"hydrated"},{"matches":"^Chunk"}]}`,
			`{contains: hydrated}`},
		{"video: true", `"video":{}`, "video: true"},
		{"video: {}", `"video":{}`, "video: true"},
		{"video: false", "", ""},
		{"video: {format: gif, size: 960x540, quality: low, fps: 5, show_actions: true, with_secrets: true}",
			`"video":{"format":"gif","fps":5,"quality":"low","show_actions":true,"size":"960x540","with_secrets":true}`,
			"video: {format: gif, size: 960x540, quality: low, fps: 5, show_actions: true, with_secrets: true}"},
	} {
		t.Run(tt.written, func(t *testing.T) {
			out := compileOne(t, "name: x\nnodes:\n  ui:\n    browser:\n      "+tt.written+
				"\n      steps:\n        - goto: https://example.com\n")
			if diags := out.Diagnostics; len(diags) > 0 {
				t.Fatalf("compile: %s", joinDiags(diags))
			}
			raw, err := json.Marshal(out.Flows[0].Request)
			if err != nil {
				t.Fatal(err)
			}
			setting, _, _ := strings.Cut(tt.written, ":")
			if tt.stored == "" && strings.Contains(string(raw), setting) || !strings.Contains(string(raw), tt.stored) {
				t.Errorf("the stored flow has not %q:\n%s", tt.stored, raw)
			}
			assertRoundTrip(t, storedJSON(t, raw))
			flow, err := storedFlow(storedJSON(t, raw))
			if err != nil {
				t.Fatal(err)
			}
			file, err := flowdsl.Decompile(flow)
			if err != nil {
				t.Fatal(err)
			}
			if tt.again == "" && strings.Contains(string(file), setting) || !strings.Contains(string(file), tt.again) {
				t.Errorf("the written file has not %q:\n%s", tt.again, file)
			}
		})
	}
}

// The API takes true and false too. The file is the same as for the settings they stand for.
func TestBrowserSettingsStoredAsATruthValue(t *testing.T) {
	for _, setting := range []string{"video", "fail_on_page_errors"} {
		for stored, want := range map[string]string{"true": setting + ": true", "false": ""} {
			out := compileOne(t, "name: x\nnodes:\n  ui:\n    browser:\n      "+setting+
				": true\n      steps:\n        - goto: https://example.com\n")
			if errs := out.Errors(); len(errs) > 0 {
				t.Fatalf("compile: %s", joinDiags(errs))
			}
			raw, err := json.Marshal(out.Flows[0].Request)
			if err != nil {
				t.Fatal(err)
			}
			raw = []byte(strings.Replace(string(raw), `"`+setting+`":{}`, `"`+setting+`":`+stored, 1))
			flow, err := storedFlow(storedJSON(t, raw))
			if err != nil {
				t.Fatal(err)
			}
			file, err := flowdsl.Decompile(flow)
			if err != nil {
				t.Fatal(err)
			}
			if want == "" && strings.Contains(string(file), setting) || !strings.Contains(string(file), want) {
				t.Errorf("%s %s is written as:\n%s", setting, stored, file)
			}
		}
	}
}

// A loop and a poll have no place for the video of a step, and the file is the last chance to say so.
func TestBrowserVideoInABodyIsAWarning(t *testing.T) {
	for _, kind := range []string{"loop:\n      items: [1, 2]", "poll:\n      max_attempts: 2"} {
		out := compileOne(
			t,
			"name: x\nnodes:\n  rounds:\n    "+kind+"\n      nodes:\n        ui:\n          browser:\n"+
				"            video: true\n            steps:\n              - goto: https://example.com\n",
		)
		if errs := out.Errors(); len(errs) > 0 {
			t.Fatalf("compile: %s", joinDiags(errs))
		}
		if text := joinDiags(out.Diagnostics); !strings.Contains(text, `browser node "ui" records no video here`) {
			t.Errorf("got %q", text)
		}
	}
}

func TestBrowserKeepDownloads(t *testing.T) {
	flow := func(setting string) string {
		return "name: x\nnodes:\n  ui:\n    browser:\n      " + setting +
			"\n      steps:\n        - goto: https://example.com\n"
	}
	for _, value := range []string{"without_secrets", "all", "none"} {
		out := compileOne(t, flow("keep_downloads: "+value))
		if diags := out.Diagnostics; len(diags) > 0 {
			t.Fatalf("compile: %s", joinDiags(diags))
		}
		raw, err := json.Marshal(out.Flows[0].Request)
		if err != nil {
			t.Fatal(err)
		}
		if want := `"keep_downloads":"` + value + `"`; !strings.Contains(string(raw), want) {
			t.Errorf("the stored flow has not %s:\n%s", want, raw)
		}
		assertRoundTrip(t, storedJSON(t, raw))
		stored, err := storedFlow(storedJSON(t, raw))
		if err != nil {
			t.Fatal(err)
		}
		file, err := flowdsl.Decompile(stored)
		if err != nil {
			t.Fatal(err)
		}
		if want := "keep_downloads: " + value; !strings.Contains(string(file), want) {
			t.Errorf("the written file has not %q:\n%s", want, file)
		}
	}
	for _, wrong := range []string{"some", "true", "''"} {
		out := compileOne(t, flow("keep_downloads: "+wrong))
		if text := joinDiags(out.Errors()); !strings.Contains(text, "without_secrets, all, none") {
			t.Errorf("%s: got %q", wrong, text)
		}
	}
}

func TestBrowserSession(t *testing.T) {
	const file = `name: x
nodes:
  sign-in:
    browser:
      keep_session: true
      steps:
        - goto: https://example.com/sign-in
    next: home
  home:
    browser:
      session: "{{sign-in.session}}"
      steps:
        - goto: https://example.com
`
	out := compileOne(t, file)
	if diags := out.Diagnostics; len(diags) > 0 {
		t.Fatalf("compile: %s", joinDiags(diags))
	}
	raw, err := json.Marshal(out.Flows[0].Request)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"keep_session":true`, `"session":"{{sign-in.session}}"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("the stored flow has not %s:\n%s", want, raw)
		}
	}
	assertRoundTrip(t, storedJSON(t, raw))

	for _, tt := range []struct{ name, old, with, want string }{
		{"a session in the file", `"{{sign-in.session}}"`, `'{"cookies":[]}'`, "session must be one reference"},
		{"two references", `"{{sign-in.session}}"`, `"{{sign-in.session}}{{sign-in.session}}"`, "session must be one reference"},
		{"a node that keeps none", "      keep_session: true\n", "", "session"},
		{"not a flag", "keep_session: true", "keep_session: often", "keep_session must be true or false"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out := compileOne(t, strings.Replace(file, tt.old, tt.with, 1))
			text := joinDiags(out.Errors())
			if !strings.Contains(text, tt.want) {
				t.Errorf("got %q, want %q", text, tt.want)
			}
			if strings.Contains(text, "cookies") {
				t.Errorf("the message repeats the session: %q", text)
			}
		})
	}
}
