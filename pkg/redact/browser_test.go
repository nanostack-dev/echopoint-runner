package redact_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"testing"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func browserResult(picture []byte) *node.BrowserExecutionResult {
	return &node.BrowserExecutionResult{
		NodeID: "ui", NodeType: spi.KindBrowser, Outputs: map[string]any{"title": "code AQI"},
		Title:       "code AQI",
		Steps:       []steps.StepResult{{Target: "text AQI"}},
		Screenshots: []node.BrowserScreenshot{{Name: "AQI", Data: picture}},
	}
}

func fieldsOf(t *testing.T, result spi.AnyResult) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(encoded, &fields))
	return fields
}

// A short secret that occurs by chance in the base64 text of a picture must not
// break the picture. Everything else of the result is masked.
func TestResultKeepsTheBytesOfAScreenshot(t *testing.T) {
	picture := []byte{1, 2, 3, 4, 5, 6}
	require.Contains(t, base64.StdEncoding.EncodeToString(picture), "AQI")

	fields := fieldsOf(t, redact.New(map[string]any{"PIN": "AQI"}, []string{"PIN"}).Result(browserResult(picture)))

	assert.Equal(t, "code "+redact.Mask, fields["title"])
	shot := fields["screenshots"].([]any)[0].(map[string]any)
	assert.Equal(t, redact.Mask, shot["name"])
	assert.Equal(t, base64.StdEncoding.EncodeToString(picture), shot["data"])
	assert.Equal(t, "text "+redact.Mask, fields["steps"].([]any)[0].(map[string]any)["target"])
}

// A short password that nobody declared, such as "pass" or "1280", must not turn a number or
// a status that the runner writes into something that a reader of the report refuses. What
// the page or the flow wrote is masked beside it.
func TestResultKeepsWhatTheRunnerWritesOfABrowserNode(t *testing.T) {
	result := browserResult([]byte{1})
	result.Steps = []steps.StepResult{
		{Index: 2, Verb: steps.Goto, Status: steps.Passed, DurationMS: 1280, Error: "pass 1280"},
	}
	result.Screenshots = []node.BrowserScreenshot{
		{Step: 2, Name: "pass", ContentType: "image/jpeg", Width: 1280, Height: 2},
	}
	result.Pages = []steps.OpenedPage{{Step: 2, URL: "/pass"}}
	result.Dialogs = []steps.Dialog{{Step: 2, Type: "alert", Message: "alert", Answer: "accepted"}}
	result.Downloads = []node.BrowserDownload{
		{Step: 2, File: "pass", Bytes: 1280, Omitted: "off"},
	}
	result.PageErrors = []steps.PageError{{Step: 2, Page: "/pass", Message: "Error: pass", Times: 2, URL: "/1280",
		Line: 1280, Column: 2, Stack: "at pass (1280)"}}
	redactor := &redact.Redactor{}
	redactor.LearnSecret("pass", "1280", "2", "goto", "jpeg", "alert", "accepted", "off")

	fields := fieldsOf(t, redactor.Result(result))

	entry := func(list string) map[string]any { return fields[list].([]any)[0].(map[string]any) }
	assert.Equal(t, map[string]any{"index": 2.0, "verb": "goto", "status": "passed", "duration_ms": 1280.0,
		"error": "*** ***"}, entry("steps"))
	assert.Equal(t, map[string]any{"step": 2.0, "name": redact.Mask, "content_type": "image/jpeg", "width": 1280.0,
		"height": 2.0}, entry("screenshots"))
	assert.Equal(t, map[string]any{"step": 2.0, "url": "/***"}, entry("pages"))
	assert.Equal(t, map[string]any{"step": 2.0, "type": "alert", "message": redact.Mask, "answer": "accepted"},
		entry("dialogs"))
	assert.Equal(t, map[string]any{"step": 2.0, "page": "/***", "message": "Error: ***", "times": 2.0, "url": "/***",
		"line": 1280.0, "column": 2.0, "stack": "at *** (***)"}, entry("page_errors"))
	assert.InDelta(t, 1280, entry("downloads")["bytes"], 0)
	assert.Equal(t, redact.Mask, entry("downloads")["file"])
	assert.Equal(t, "off", entry("downloads")["omitted"])
}

// A browser and whoever saves a file put other signs into its name, and the secret with them.
func TestResultMasksADownloadNamedAfterASecretInTheFormOfAFileName(t *testing.T) {
	for file, want := range map[string]string{
		"s3cr3t token 1.pdf":  redact.Mask, // for s3cr3t_token_1
		"x Qa_key_9.pdf":      redact.Mask, // for Qa:key/9
		"my-s3cr3t_token_1.p": "my-***.p",  // the literal secret
		"receipt.pdf":         "receipt.pdf",
	} {
		result := browserResult([]byte{1})
		result.Downloads = []node.BrowserDownload{{Step: 2, File: file, Bytes: 1}}
		redactor := &redact.Redactor{}
		redactor.LearnSecret("s3cr3t_token_1", "Qa:key/9", "://")

		fields := fieldsOf(t, redactor.Result(result))

		assert.Equal(t, want, fields["downloads"].([]any)[0].(map[string]any)["file"])
	}
}

// A secret too short to mask by value withholds everything the page could carry
// it in, the pictures included.
func TestResultOfABrowserNodeWithAWithheldValueIsSealed(t *testing.T) {
	redactor := &redact.Redactor{}
	redactor.LearnOutput("ui", "values", "42")
	result := browserResult([]byte{1})
	result.PageErrors = []steps.PageError{{Message: "Error: 42"}}

	fields := fieldsOf(t, redactor.Result(result))

	assert.NotContains(t, fields, "page_errors")
	assert.NotContains(t, fields, "screenshots")
	assert.NotContains(t, fields, "steps")
	assert.NotContains(t, fields, "title")
	assert.Equal(t, redact.Mask, fields["outputs"].(map[string]any)["title"])
}

// A node can show a withheld value that another node produced.
func TestSealReducesTheReportOfANodeThatShowsAWithheldValue(t *testing.T) {
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	redact.LearnOutput(ctx, "mint", "pin", []any{"42"})
	assert.True(t, redact.Withheld(ctx, "mint.pin"))
	assert.True(t, redact.Withheld(ctx, "mint.pin.0"))
	assert.False(t, redact.Withheld(ctx, "mint.pins"))
	assert.False(t, redact.Sealed(ctx, "ui"))
	redact.Seal(ctx, "ui")
	assert.True(t, redact.Sealed(ctx, "ui"))

	result := browserResult([]byte{1})
	result.AssertionResults = []spi.AssertionResult{{Actual: "42", Expected: "42", Error: "42 is not a number"}}
	fields := fieldsOf(t, redactor.Result(result))
	compared := fields["assertion_results"].([]any)[0].(map[string]any)
	for _, key := range []string{"actual", "expected", "error"} {
		assert.Equal(t, redact.Mask, compared[key])
	}

	assert.NotContains(t, fields, "screenshots")
	assert.NotContains(t, fields, "title")
	assert.Equal(t, redact.Mask, fields["outputs"].(map[string]any)["title"])
}

func TestWatchGivesTheValuesMaskedByValue(t *testing.T) {
	var got []string
	add := func(secrets ...string) { got = append(got, secrets...) }
	redact.Watch(context.Background(), add)()
	assert.Empty(t, got)

	ctx := redact.WithLearner(t.Context(), redact.New(map[string]any{"KEY": "a"}, []string{"KEY"}))
	redact.LearnOutput(ctx, "mint", "token", "long-enough")
	stop := redact.Watch(ctx, add)
	assert.ElementsMatch(t, []string{"a", "long-enough"}, got)
	redact.LearnOutput(ctx, "mint", "other", []any{"learned-later", "42"})
	assert.ElementsMatch(t, []string{"a", "long-enough", "learned-later"}, got)
	stop()
	redact.LearnOutput(ctx, "mint", "last", "learned-last")
	assert.NotContains(t, got, "learned-last")
}

// A password is masked by value however short it is, and no node is sealed for it, not even
// when an output learns the same value later.
func TestLearnSecretMasksAShortPassword(t *testing.T) {
	redact.LearnSecret(context.Background(), "nobody hears it")
	redactor := &redact.Redactor{}
	ctx := redact.WithLearner(t.Context(), redactor)
	var got []string
	defer redact.Watch(ctx, func(secrets ...string) { got = append(got, secrets...) })()
	redact.LearnSecret(ctx, "q7", "", "YWRhOnE3")
	redact.LearnSecret(ctx, "q7")
	assert.Equal(t, []string{"q7", "YWRhOnE3"}, got)
	assert.Equal(t, "Basic *** is ada:***", redactor.Text("Basic YWRhOnE3 is ada:q7"))

	redact.LearnOutput(ctx, "ui", "pin", "q7")
	assert.False(t, redact.Withheld(ctx, "ui.pin"))
	assert.False(t, redact.Sealed(ctx, "ui"))
}

func TestHideCutMasksTheStartOfASecretAtACut(t *testing.T) {
	secret := map[string]any{"KEY": `token-&-value`}
	ctx := redact.WithLearner(t.Context(), redact.New(secret, []string{"KEY"}))
	for text, want := range map[string]string{
		"found token-&…":                `found ***…`,
		`"token-&amp;-va…", not "tok…"`: `"***…", not "***…"`,
		"toktoken-…":                    "tok***…",
		"found to…":                     "found to…",
		"token-&":                       "token-&",
		"to be continued…":              "to be continued…",
	} {
		assert.Equal(t, want, redact.HideCut(ctx, text))
	}
	assert.Equal(t, "token-…", redact.HideCut(context.Background(), "token-…"))
}

// A page shows a key file on one line. A short value between line breaks is left alone: it
// would mask every word that has it.
func TestTextMasksASecretOfSeveralLinesOnOneLine(t *testing.T) {
	redactor := redact.New(map[string]any{"KEY": "BEGIN\nc2Vj  cmV0\nEND\n", "WORD": "\nat\n"}, []string{"KEY", "WORD"})
	assert.Equal(t, "refused *** at the door", redactor.Text("refused BEGIN c2Vj cmV0 END at the door"))
	assert.Equal(t, "refused *** at the door", redactor.Text("refused BEGIN\nc2Vj  cmV0\nEND\n at the door"))
}

// A document is masked like any secret, and a browser does not search its pages for it.
func TestLearnDocumentKeepsItFromAWatcher(t *testing.T) {
	redactor := redact.New(map[string]any{"SAVED": "the whole saved session"}, []string{"SAVED"})
	redactor.LearnDocument("the whole saved session")
	redactor.LearnDocument("the whole new session")
	redactor.LearnDocument("{}")
	var watched []string
	defer redactor.Watch(func(secrets ...string) { watched = append(watched, secrets...) })()
	redactor.LearnDocument("one more session")
	redactor.LearnSecret("token")

	assert.Equal(t, []string{"token"}, watched)
	for _, text := range []string{"the whole saved session", "the whole new session", "one more session", "token"} {
		assert.Equal(t, redact.Mask, redactor.Text(text))
	}
	assert.Equal(t, "{}", redactor.Text("{}"), "too short for a document")
}
