package redact_test

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// urlWriters are the ways a part of a URL is escaped.
func urlWriters() map[string]func(string) string {
	hexDigits := regexp.MustCompile(`%[0-9A-F]{2}`)
	lower := func(escape func(string) string) func(string) string {
		return func(s string) string { return hexDigits.ReplaceAllStringFunc(escape(s), strings.ToLower) }
	}
	component := func(s string) string {
		// encodeURIComponent leaves these as they are.
		escaped := strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
		return strings.NewReplacer("%21", "!", "%27", "'", "%28", "(", "%29", ")", "%2A", "*").Replace(escaped)
	}
	addressBar := func(s string) string {
		return strings.NewReplacer(" ", "%20", `"`, "%22", "<", "%3C", ">", "%3E", "#", "%23", "'", "%27").Replace(s)
	}
	return map[string]func(string) string{
		"QueryEscape": url.QueryEscape, "QueryEscape, lower case": lower(url.QueryEscape),
		"PathEscape": url.PathEscape, "PathEscape, lower case": lower(url.PathEscape),
		"whole path":         func(s string) string { return (&url.URL{Path: s}).EscapedPath() },
		"encodeURIComponent": component, "encodeURIComponent, lower case": lower(component),
		"address bar": addressBar,
	}
}

// A sign-in page carries the address that it was reached from inside its own
// query, so the secret of that address is escaped once more there.
func TestText_MasksASecretInAURLInsideAnotherURL(t *testing.T) {
	const secret = `s3/cr+et= &'%2F(é)`
	redactor := redact.New(map[string]any{"token": secret}, []string{"token"})
	for innerName, inner := range urlWriters() {
		for outerName, outer := range urlWriters() {
			t.Run(innerName+" in "+outerName, func(t *testing.T) {
				once := inner(secret)
				twice := outer(once)
				thrice := outer(twice)
				for _, written := range []string{once, twice, thrice} {
					page := fmt.Sprintf(`<a href="/login?next=%s">to %s</a>`, written, written)
					assert.Equal(t, `<a href="/login?next=***">to ***</a>`, redactor.Text(page), written)
				}
			})
		}
	}
}

// The runner escapes a URL and then writes it as JSON; a page writes it as HTML.
func TestText_MasksAnEscapedSecretInsideJSONAndHTML(t *testing.T) {
	const secret = `a/"b"&c`
	redactor := redact.New(map[string]any{"token": secret}, []string{"token"})
	for _, written := range []string{`a%2F%22b%22\u0026c`, `a%2f%22b%22&amp;c`, `a%252F%2522b%2522%2526c`} {
		assert.Equal(t, "x=***;", redactor.Text("x="+written+";"), written)
	}
}

func TestText_MasksASecretThatHasAPercentSign(t *testing.T) {
	redactor := redact.New(map[string]any{"a": "p%2", "b": "50%", "c": "q%25r"}, []string{"a", "b", "c"})
	for _, written := range []string{"p%2", "p%252", "p%25252", "50%", "50%25", "50%2525", "q%25r", "q%2525r"} {
		assert.Equal(t, "x=***;", redactor.Text("x="+written+";"), written)
	}
}

// The escaped "%" of such a secret and what follows it read as a sign that was escaped twice.
func TestText_MasksAnEscapedSecretThatEndsInAPercentSign(t *testing.T) {
	redactor := redact.New(map[string]any{"a": "cut%2", "b": "half%"}, []string{"a", "b"})
	assert.Equal(t, "***5, ***2F", redactor.Text("cut%2525, half%252F"))
}

// Forms that begin alike are compared once up to where they differ.
func TestText_FindsEachOfManySecretsThatBeginAlike(t *testing.T) {
	inputs := map[string]any{}
	var keys, secrets []string
	for _, end := range []string{"", "/", "/x", " x", "+x", "%x", "%2Fx", "%25x", "%2", "%252", "&x", "=", "==", "x/y", "x+y", "x y"} {
		secret := "https://files.example/" + strings.Repeat("long/", 60) + "key" + end
		inputs[secret] = secret
		keys, secrets = append(keys, secret), append(secrets, secret)
	}
	redactor := redact.New(inputs, keys)
	for name, write := range urlWriters() {
		for _, secret := range secrets {
			for _, written := range []string{secret, write(secret), url.QueryEscape(write(secret))} {
				assert.Equal(t, "u=***;", redactor.Text("u="+written+";"), "%s: %s", name, written)
			}
			other := strings.Replace(secret, "key", "kez", 1)
			assert.Equal(t, write(other), redactor.Text(write(other)), name)
		}
	}
}

// Each byte of such a text begins a long part of the secret. Compared in full, this takes minutes.
func TestText_MasksTheRestOfATextThatTakesTooLong(t *testing.T) {
	const size = 1 << 20
	page := "short " + strings.Repeat("a", size)
	for _, secret := range []string{strings.Repeat("a", size/2), strings.Repeat("a", size/2) + "b"} {
		redactor := redact.New(map[string]any{"token": secret}, []string{"token"})
		text := redactor.Text(page + " end")
		assert.True(t, strings.HasPrefix(text, "short ") && strings.HasSuffix(text, redact.Mask))
		assert.Less(t, len(text), size/2)
		held, err := redactor.MayHold("ui", strings.NewReader(page))
		require.NoError(t, err)
		assert.True(t, held, "a file that cannot be searched may hold it")
	}
	key := redact.New(map[string]any{"token": strings.Repeat("A", 40) + "b"}, []string{"token"})
	zeros := strings.Repeat("A", size)
	assert.Equal(t, zeros, key.Text(zeros), "a secret of usual length does not take too long")
}

func TestText_LeavesTextThatOnlyLooksLikeAnEscapedSecret(t *testing.T) {
	redactor := redact.New(map[string]any{"path": "a/b", "word": "K1", "sign": "x%"}, []string{"path", "word", "sign"})
	for _, text := range []string{
		"a%2Fc", "a%252Fc", "a%2", "a%", "a%25", "%2F", "%252F%252F", "a%5Cb", "a%zzb", "a b", "a+b", "a%2525",
		// Nobody escapes a letter or a digit.
		"%4B1", "K%31", "%254B1",
	} {
		assert.Equal(t, text, redactor.Text(text))
	}
}

func TestText_MasksSecretsThatOverlapAsOne(t *testing.T) {
	redactor := redact.New(map[string]any{"a": "one/two", "b": "two/three", "c": "two"}, []string{"a", "b", "c"})
	assert.Equal(t, "x***x", redactor.Text("xone/two/threex"))
	assert.Equal(t, "x***x", redactor.Text("xone%252Ftwo%252Fthreex"))
	assert.Equal(t, "******, ***", redactor.Text("twotwo, two"), "side by side is not overlap")
}

func TestACutInsideAnEscapedSecretLeavesNoPartOfIt(t *testing.T) {
	const next = "?next=ab%252Fcd%252Fef"
	ctx := redact.WithLearner(t.Context(), redact.New(map[string]any{"KEY": "ab/cd/ef"}, []string{"KEY"}))
	for cut := len("?next=") + 1; cut < len(next); cut++ {
		assert.Equal(t, len("?next="), redact.SafeCut(ctx, next, cut))
		if cut >= len("?next=ab%252F") {
			assert.Equal(t, "?next=***…", redact.HideCut(ctx, next[:cut]+"…"))
		}
	}
	assert.Equal(t, "ab%252F%41…", redact.HideCut(ctx, "ab%252F%41…"), "goes on with another sign")
}
