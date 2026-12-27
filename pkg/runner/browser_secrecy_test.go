package runner_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"image"
	_ "image/jpeg" // the format of the pictures
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

const (
	pageToken = "tok-FROM-PAGE-98765"
	keyFile   = "BEGIN KEY\nc2VjcmV0  a2V5\nEND KEY"
)

// secretPage writes public text in blue and a secret in green, so that a test
// can look for a color in a picture. script runs at the end of the page.
func secretPage(secret, script string) string {
	return `<title>Keys</title><style>p,input{font:bold 40px sans-serif;margin:8px}</style>
		<p style="color:#00f">Your key</p><p id="secret" data-testid="secret" style="color:#080">` + secret + `</p>
		<label>PIN <input id="pin" style="color:#080"></label><script>` + script + `</script>`
}

// runBrowserFlow runs nodes against a server that shows page at / and returns
// {"token": pageToken, "pin": 48213} at /mint.
func runBrowserFlow(
	t *testing.T, page, nodes, edges string, opts ...runner.Option,
) (map[string]any, string, error) {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(page)) })
	mux.HandleFunc("/mint", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"token":"` + pageToken + `","pin":48213}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	observer := &recordingObserver{}
	opts = append(opts, runner.WithBrowsers(browserHost(t)), runner.WithObserver(observer))
	logs := captureLogs(t)
	definition := `{"name":"ui","nodes":[` + strings.ReplaceAll(nodes, "SERVER", server.URL) + `],
		"edges":[` + edges + `]}`
	inputs := map[string]any{
		"API_KEY": pageToken, "EMOJI_KEY": "tok-FROM\U0001F600PAGE", "WORD": "video", "NUMBER": "80",
		"KEY_FILE": keyFile,
	}
	result, err := runner.Run(browserFlow(t, definition), inputs,
		opts...)
	reported := []string{logs.String()}
	if err != nil {
		reported = append(reported, err.Error())
	}
	for _, value := range []any{result, observer.flowResult, observer.nodeResults} {
		encoded, marshalErr := json.Marshal(value)
		require.NoError(t, marshalErr)
		reported = append(reported, string(encoded))
	}
	return reportedFields(t, result.ExecutionResults["ui"]), strings.Join(reported, "\n"), err
}

// assertHidden fails with the text around a secret, not with the whole report.
func assertHidden(t *testing.T, reported, secret string) {
	t.Helper()
	if at := strings.Index(reported, secret); at >= 0 {
		assert.Fail(t, "the report shows the secret", reported[max(0, at-80):min(len(reported), at+len(secret)+80)])
	}
}

// colors counts the blue pixels, of the public text, and the green ones, of a
// secret, in each picture of a result. A picture without data counts none.
func colors(t *testing.T, fields map[string]any) ([]int, []int) {
	t.Helper()
	encoded, err := json.Marshal(fields["screenshots"])
	require.NoError(t, err)
	var shots []node.BrowserScreenshot
	require.NoError(t, json.Unmarshal(encoded, &shots))
	blue, green := make([]int, len(shots)), make([]int, len(shots))
	for i, shot := range shots {
		if len(shot.Data) == 0 {
			continue
		}
		picture, _, decodeErr := image.Decode(bytes.NewReader(shot.Data))
		require.NoError(t, decodeErr)
		for y := range picture.Bounds().Dy() {
			for x := range picture.Bounds().Dx() {
				r, g, b, _ := picture.At(x, y).RGBA()
				switch r, g, b = r>>8, g>>8, b>>8; {
				case b > 200 && r < 80 && g < 80:
					blue[i]++
				case g > 90 && r < 60 && b < 60:
					green[i]++
				}
			}
		}
	}
	return blue, green
}

const mintNode = `{"id":"mint","type":"request","data":{"method":"GET","url":"SERVER/mint"},"assertions":[],"outputs":[
	{"name":"token","secret":true,"extractor":{"type":"json_path","path":"$.token"}},
	{"name":"pin","secret":true,"extractor":{"type":"json_path","path":"$.pin"}}]}`

func uiNode(outputs, steps string) string {
	return `{"id":"ui","type":"browser","data":{"base_url":"SERVER","steps":[{"goto":"/"},` + steps + `]},
		"assertions":[],"outputs":[` + outputs + `]}`
}

// Without a secret, the picture shows the text in green: the other tests look for a
// color that is there.
func TestRun_BrowserPictureShowsWhatIsNotSecret(t *testing.T) {
	fields, _, err := runBrowserFlow(t, secretPage(pageToken, ""), uiNode("", `{"screenshot":"page"}`), "")
	require.NoError(t, err)
	blue, green := colors(t, fields)
	require.Len(t, green, 1)
	assert.Positive(t, blue[0])
	assert.Positive(t, green[0])
}

// The page knows every secret of the run, also one that no step names.
func TestRun_BrowserPicturesCoverSecretsThatNoStepNames(t *testing.T) {
	t.Run("a secret input", func(t *testing.T) {
		fields, reported, err := runBrowserFlow(t, secretPage(pageToken, ""), uiNode("", `{"screenshot":"page"}`), "",
			runner.WithSecretInputKeys([]string{"API_KEY"}))
		require.NoError(t, err)
		blue, green := colors(t, fields)
		assert.Positive(t, blue[0])
		assert.Zero(t, green[0])
		assertHidden(t, reported, pageToken)
	})
	t.Run("a secret output of an earlier node", func(t *testing.T) {
		fields, _, err := runBrowserFlow(t, secretPage(pageToken, ""), mintNode+","+uiNode("", `{"screenshot":"page"}`),
			`{"id":"e","source":"mint","target":"ui"}`)
		require.NoError(t, err)
		blue, green := colors(t, fields)
		assert.Positive(t, blue[0])
		assert.Zero(t, green[0])
	})
}

// learnedObserver tells when a node has finished: its secrets are known then.
type learnedObserver struct {
	engine.NoopObserver

	finished chan struct{}
}

func (o learnedObserver) NodeFinished(evt engine.NodeFinishedEvent) {
	if evt.NodeID == "mint" {
		close(o.finished)
	}
}

// Another branch of the flow can learn a secret while the page is open, also during the
// step that fails.
func TestRun_BrowserPicturesCoverASecretLearnedDuringTheSteps(t *testing.T) {
	for name, steps := range map[string]string{
		"before a picture": `{"expect":{"testid":"secret"},"contains":"tok-"},{"screenshot":"page"}`,
		"before a failure": `{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":3000}`,
	} {
		t.Run(name, func(t *testing.T) {
			opened, learned := make(chan struct{}), learnedObserver{finished: make(chan struct{})}
			mux := http.NewServeMux()
			mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
				// goto has ended by then, so the run learns the secret during the next step.
				_, _ = w.Write([]byte(secretPage("", `setTimeout(async () => {
					secret.textContent = await (await fetch("/later")).text() }, 700)`)))
			})
			mux.HandleFunc("/later", func(w http.ResponseWriter, _ *http.Request) {
				close(opened)
				<-learned.finished
				_, _ = w.Write([]byte(pageToken))
			})
			mux.HandleFunc("/mint", func(w http.ResponseWriter, _ *http.Request) {
				<-opened
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"token":"` + pageToken + `"}`))
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			nodes := uiNode("", steps) + `,
				{"id":"mint","type":"request","data":{"method":"GET","url":"SERVER/mint"},"assertions":[],"outputs":[
					{"name":"token","secret":true,"extractor":{"type":"json_path","path":"$.token"}}]}`
			definition := `{"name":"ui","edges":[],"nodes":[` + strings.ReplaceAll(nodes, "SERVER", server.URL) + `]}`
			result, err := runner.Run(browserFlow(t, definition), nil,
				runner.WithBrowsers(browserHost(t)), runner.WithObserver(learned))
			assert.Equal(t, name == "before a failure", err != nil)
			blue, green := colors(t, reportedFields(t, result.ExecutionResults["ui"]))
			require.Len(t, green, 1)
			assert.Positive(t, blue[0])
			assert.Zero(t, green[0])
		})
	}
}

const secretOutput = `{"name":"token","secret":true,"extractor":{"type":"json_path","path":"$.values.k"}}`

// Nobody knows the value of a secret output before a step reads it, so no picture
// of its node stays. Its text is masked, also when the node fails after the read
// or before it.
func TestRun_BrowserNodeWithASecretOutput(t *testing.T) {
	const read = `{"screenshot":"before"},{"read":{"testid":"secret"},"save_as":"k"},{"screenshot":"after"}`
	const failing = `{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`
	for name, tt := range map[string]struct {
		steps, code string
		known       bool
	}{
		"passed":              {read, "", true},
		"failed after it":     {read + "," + failing, "BROWSER_EXPECTATION_FAILED", true},
		"failed before it":    {failing + "," + read, "BROWSER_EXPECTATION_FAILED", false},
		"failed without text": {`{"click":{"testid":"nothing"},"timeout_ms":300},` + read, "BROWSER_STEP_FAILED", false},
	} {
		t.Run(name, func(t *testing.T) {
			fields, reported, err := runBrowserFlow(t, secretPage(pageToken, ""), uiNode(secretOutput, tt.steps), "")
			assertHidden(t, reported, pageToken)
			_, green := colors(t, fields)
			for _, pixels := range green {
				assert.Zero(t, pixels)
			}
			if tt.known {
				assert.Len(t, fields["steps"], 1+strings.Count(tt.steps, `{"screenshot"`)+
					strings.Count(tt.steps, `{"read"`)+strings.Count(tt.steps, `{"expect"`))
				shot, isShot := fields["screenshots"].([]any)[0].(map[string]any)
				require.True(t, isShot)
				assert.Equal(t, "may_show_secret", shot["omitted"])
				assert.NotContains(t, shot, "data")
			}
			if tt.code == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Equal(t, tt.code, fields["error_code"])
			if !tt.known {
				assert.Contains(t, err.Error(), "step 2 (")
				assert.NotContains(t, fields, "steps")
			}
		})
	}
}

// A short secret output cannot be found in the report, so the report has no text of
// the page.
func TestRun_BrowserNodeWithAShortSecretOutput(t *testing.T) {
	for name, more := range map[string]string{
		"passed": "", "failed": `,{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`,
	} {
		t.Run(name, func(t *testing.T) {
			fields, reported, err := runBrowserFlow(t, secretPage("48213", ""),
				uiNode(secretOutput, `{"read":{"testid":"secret"},"save_as":"k"}`+more), "")
			assert.Equal(t, more != "", err != nil)
			assertHidden(t, reported, "48213")
			assert.NotContains(t, fields, "steps")
		})
	}
}

// The value of a secret output is known only at the end. The texts that were cut before
// hold no part of it either.
func TestRun_BrowserNodeCutsNoSecretOutputInTwo(t *testing.T) {
	page := secretPage(pageToken, `const long = "x".repeat(2040) + "`+pageToken+`"; document.title = long;
		history.replaceState(0, "", "#" + "x".repeat(2010) + "`+pageToken+`"); setTimeout(() => alert(long), 100)`)
	_, reported, err := runBrowserFlow(t, page, uiNode(secretOutput, `{"read":{"testid":"secret"},"save_as":"k"},
		{"expect":{"testid":"nothing"},"timeout_ms":500}`), "")
	require.Error(t, err)
	assertHidden(t, reported, "tok-FROM")
}

// A picture that was taken before a read with secret: true can show what it read.
func TestRun_BrowserDropsPicturesFromBeforeASecretRead(t *testing.T) {
	fields, reported, err := runBrowserFlow(t, secretPage(pageToken, ""), uiNode("",
		`{"screenshot":"before"},{"read":{"testid":"secret"},"save_as":"k","secret":true},{"screenshot":"after"}`), "")
	require.NoError(t, err)
	assertHidden(t, reported, pageToken)
	blue, green := colors(t, fields)
	assert.Equal(t, []int{0, 0}, green)
	assert.Zero(t, blue[0])
	assert.Positive(t, blue[1])
}

// The page can repeat a short secret that a step read in its title and its address.
// They are masked by name for everybody who takes them.
func TestRun_BrowserNodeThatReadsAShortSecret(t *testing.T) {
	page := secretPage("48213", `document.title = "pin " + secret.textContent;
		history.replaceState(0, "", "#" + secret.textContent)`)
	const read = `{"read":{"testid":"secret"},"save_as":"k","secret":true}`
	next := `{"id":"next","type":"browser","data":{"steps":[{"goto":"SERVER/"},
		{"fill":{"label":"PIN"},"value":"{{ui.title}} {{ui.final_url}}"}]},"assertions":[],"outputs":[]}`
	t.Run("the next node", func(t *testing.T) {
		_, reported, err := runBrowserFlow(t, page, uiNode("", read)+","+next,
			`{"id":"f","source":"ui","target":"next"}`)
		require.NoError(t, err)
		assertHidden(t, reported, "48213")
	})
	t.Run("an output that is not declared secret", func(t *testing.T) {
		_, reported, err := runBrowserFlow(t, page, uiNode(
			`{"name":"code","extractor":{"type":"json_path","path":"$.values.k"}},
			{"name":"headline","extractor":{"type":"json_path","path":"$.title"}}`, read), "")
		require.NoError(t, err)
		assertHidden(t, reported, "48213")
	})
	t.Run("a loop", func(t *testing.T) {
		_, reported, err := runBrowserFlow(t, page, `{"id":"loop","type":"loop","data":{"items":[1,2],"body":{
			"nodes":[`+uiNode("", read)+`],"edges":[]}},"assertions":[],"outputs":[]}`, "")
		require.NoError(t, err)
		assertHidden(t, reported, "48213")
	})
	t.Run("a failure", func(t *testing.T) {
		fields, reported, err := runBrowserFlow(t, page, uiNode("", read+
			`,{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`), "")
		require.Error(t, err)
		assert.Contains(t, fields["error_message"], `found "***", expected "nothing"`)
		assertHidden(t, reported, "48213")
	})
}

// A secret output of fewer than six characters is masked by name only. A browser
// node that uses it reports nothing that could show it.
func TestRun_BrowserNodeSealsAReportWithAWithheldValue(t *testing.T) {
	page := secretPage("", `pin.oninput = () => { document.title = "pin " + pin.value; secret.textContent = pin.value;
		history.replaceState(0, "", "#" + pin.value) }
		pin.onchange = async () => {}`) + `<input type="file" id="file"><script>file.onchange = async () => {
		pin.value = await file.files[0].text(); pin.oninput() }</script>`
	const fill = `{"fill":{"label":"PIN"},"value":"{{mint.pin}}"},{"screenshot":"filled"}`
	for name, ui := range map[string]string{
		"typed":                           uiNode("", fill),
		"with a failure":                  uiNode("", fill+`,{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`),
		"in an address that is not valid": uiNode("", `{"goto":"{{mint.pin}}://"}`),
		"with a failed assertion": strings.Replace(uiNode("", fill), `"assertions":[]`, `"assertions":[
			{"extractor_type":"json_path","extractor_data":{"path":"$.title"},
			"operator_type":"equals","operator_data":{"value":"nothing"}}]`, 1),
		"from a file": strings.Replace(uiNode("", `{"upload":{"css":"#file"},"files":["pin"]},
			{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`), `"data":{`,
			`"data":{"files":{"pin":{"filename":"pin.txt","content":"{{mint.pin}}"}},`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			// The next browser gets the value from the title of this one.
			next := `{"id":"next","type":"browser","run_when":"always","data":{"steps":[{"goto":"SERVER/"},
				{"fill":{"label":"PIN"},"value":"{{ui.title}}"}]},"assertions":[],"outputs":[]}`
			fields, reported, err := runBrowserFlow(t, page, mintNode+","+ui+","+next,
				`{"id":"e","source":"mint","target":"ui"},{"id":"f","source":"ui","target":"next"}`)
			assert.Equal(t, name != "typed", err != nil)
			assertHidden(t, reported, "48213")
			assert.Equal(t, map[string]any{"mint.pin": redact.Mask}, fields["inputs"])
			for _, field := range []string{"steps", "screenshots", "title", "final_url"} {
				assert.NotContains(t, fields, field)
			}
			outputs, isMap := fields["outputs"].(map[string]any)
			require.True(t, isMap)
			assert.Equal(t, redact.Mask, outputs["title"])
		})
	}
}

// Every text of a report is cut somewhere. The first part of a secret at the cut
// does not stay: masking by value would not find it.
func TestRun_BrowserReportCutsNoSecretInTwo(t *testing.T) {
	const half = "tok-FROM"
	for name, tt := range map[string]struct{ script, steps string }{
		"title":         {`document.title = "x".repeat(2040) + "` + pageToken + `"`, `{"expect":"page","url":"/"}`},
		"half an emoji": {`document.title = "x".repeat(2039) + "tok-FROM\u{1F600}PAGE"`, `{"expect":"page","url":"/"}`},
		"final_url":     {`history.replaceState(0, "", "#" + "x".repeat(2010) + "` + pageToken + `")`, `{"screenshot":"page"}`},
		"a dialog": {`setTimeout(() => alert("x".repeat(2040) + "` + pageToken + `"), 100)`,
			`{"expect":{"testid":"nothing"},"timeout_ms":500}`},
		"an error": {`secret.textContent = "x".repeat(290) + "` + pageToken + `"`,
			`{"expect":{"testid":"secret"},"text":"nothing","timeout_ms":300}`},
		"a page that opened": {`secret.textContent = "open"; secret.onclick = () =>
			open("/#" + "x".repeat(2010) + "` + pageToken + `")`, `{"click":{"testid":"secret"}}`},
		"a download": {`secret.innerHTML = "<a>get</a>"; const link = secret.firstChild;
			link.href = "/?" + "x".repeat(2010) + "` + pageToken + `"; link.download = "y".repeat(2036) + "` + pageToken + `"`,
			`{"click":{"text":"get"},"downloads":"report"}`},
		"a target and a name": {`secret.textContent = "x".repeat(2030) + "` + pageToken + `"`,
			`{"read":{"testid":"secret"},"save_as":"k"},{"click":{"text":"{{steps.k}}?"},"name":"{{steps.k}}","timeout_ms":300}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, reported, _ := runBrowserFlow(t, secretPage("", tt.script), uiNode("", tt.steps), "",
				runner.WithSecretInputKeys([]string{"API_KEY", "EMOJI_KEY"}))
			assert.Contains(t, reported, "xxxxxxxx")
			assertHidden(t, reported, half)
		})
	}
}

// failingPage throws errors 100 ms after it has loaded, one for each expression.
func failingPage(errors ...string) string {
	const start, end = `setTimeout(() => { throw `, ` }, 100);`
	return secretPage("", start+strings.Join(errors, end+start)+end)
}

func pageErrorNode(outputs, steps string) string {
	return strings.Replace(uiNode(outputs, steps), `"data":{`, `"data":{"fail_on_page_errors":true,`, 1)
}

// The page writes the text, the stack and the address of an error, and the report quotes
// them in the list, in the step and in the failure of the node.
func TestRun_BrowserPageErrorsHoldNoSecret(t *testing.T) {
	const wait = `{"expect":{"testid":"nothing"},"timeout_ms":600}`
	long := func(length int) string {
		return fmt.Sprintf(`new Error("x".repeat(%d) + "%s")`, length-len("Error: "), pageToken)
	}
	for name, tt := range map[string]struct {
		page, steps, hidden string
	}{
		"the text": {failingPage(`new Error("xxxxxxxx refused ` + pageToken + `")`), wait, pageToken},
		"the kind and the stack": {failingPage(`Object.assign(new Error("xxxxxxxx"), {name: "` + pageToken + `",
			stack: "Error: xxxxxxxx\n    at ` + pageToken + ` (app.js:1:1)"})`), wait, pageToken},
		"a stack with the secret at its cut": {failingPage(`Object.assign(new Error("xxxxxxxx"), {stack: "Error: xxxxxxxx\n    at " +
			"y".repeat(2010) + "` + pageToken + `"})`), wait, "tok-FROM"},
		"texts with the secret at their cuts": {failingPage(long(1<<10-10), long(2<<10-10)), wait, "tok-FROM"},
		"the address of a script": {secretPage("", `setTimeout(() => { const s = document.createElement("script");
			s.textContent = "throw new Error('xxxxxxxx')\n//# sourceURL=http://127.0.0.1/" + "y".repeat(2015) + "`+
			pageToken+`"; document.body.append(s) }, 100)`), wait, "tok-FROM"},
		"the address of a page that opened": {secretPage("", `secret.textContent = "open"; secret.onclick = () => {
			const page = open("about:blank"); page.location = "/#" + "y".repeat(2015) + "`+pageToken+`";
			page.setTimeout("throw new Error('xxxxxxxx')", 0) }`), `{"click":{"testid":"secret"}}`, "tok-FROM"},
		// saltimbanque writes the text of an error on one line.
		"a secret of several lines": {failingPage(`new Error("xxxxxxxx " + ` + strconv.Quote(keyFile) + `)`), wait, "c2VjcmV0"},
	} {
		t.Run(name, func(t *testing.T) {
			fields, reported, err := runBrowserFlow(t, tt.page, pageErrorNode("", tt.steps), "",
				runner.WithSecretInputKeys([]string{"API_KEY", "KEY_FILE"}))
			require.Error(t, err)
			require.NotEmpty(t, fields["page_errors"])
			assert.Contains(t, reported, "xxxxxxxx")
			assertHidden(t, reported, tt.hidden)
		})
	}
}

// Nobody knows the value of a secret output when a step fails before the read, so nothing
// that the page wrote stays, also not the errors.
func TestRun_BrowserPageErrorsOfASealedReport(t *testing.T) {
	fields, reported, err := runBrowserFlow(t, failingPage(`new Error("`+pageToken+`")`), pageErrorNode(secretOutput,
		`{"expect":{"testid":"nothing"},"timeout_ms":600},{"read":{"testid":"secret"},"save_as":"k"}`), "")
	require.Error(t, err)
	assertHidden(t, reported, pageToken)
	assert.Equal(t, "BROWSER_EXPECTATION_FAILED", fields["error_code"])
	assert.NotContains(t, fields, "page_errors")

	fields, reported, err = runBrowserFlow(t, secretPage(pageToken, `throw new Error(secret.textContent)`),
		pageErrorNode(secretOutput, `{"read":{"testid":"secret"},"save_as":"k"}`), "")
	require.Error(t, err)
	assertHidden(t, reported, pageToken)
	assert.Equal(t, "BROWSER_PAGE_ERROR", fields["error_code"])
	assert.Contains(t, err.Error(), "step 1 (goto) failed; the reason is left out")
	assert.NotContains(t, fields, "page_errors")
}

// The result of a loop has no place for the list, but the node inside fails the same.
func TestRun_BrowserPageErrorInALoop(t *testing.T) {
	ui := pageErrorNode("", `{"expect":{"testid":"nothing"},"timeout_ms":600}`)
	_, reported, err := runBrowserFlow(t, failingPage(`new Error("no stock for `+pageToken+`")`),
		`{"id":"loop","type":"loop","data":{"items":[1],"body":{"nodes":[`+ui+`],"edges":[]}},
			"assertions":[],"outputs":[]}`, "", runner.WithSecretInputKeys([]string{"API_KEY"}))
	require.ErrorContains(t, err, "Error: no stock for ***")
	assert.NotContains(t, reported, `"page_errors"`)
	assertHidden(t, reported, pageToken)
}
