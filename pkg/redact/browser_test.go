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

// A secret too short to mask by value withholds everything the page could carry
// it in, the pictures included.
func TestResultOfABrowserNodeWithAWithheldValueIsSealed(t *testing.T) {
	redactor := &redact.Redactor{}
	redactor.LearnOutput("ui", "values", "42")

	fields := fieldsOf(t, redactor.Result(browserResult([]byte{1})))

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
