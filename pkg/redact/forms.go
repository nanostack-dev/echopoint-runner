package redact

import (
	"encoding/hex"
	"html"
	"iter"
	"net/url"
	"strings"
	"unicode/utf8"
)

// writtenForms finds secrets in text, in every form that a report writes them in:
//   - the value itself;
//   - the form HTML source writes it in: the html of an email keeps a link as
//     href="…&amp;…";
//   - the value on one line, as a page shows a key file, and as saltimbanque writes
//     the text of a page error;
//   - each of these as a JSON encoder writes it: json.Marshal escapes &, < and >
//     as \u00XX, an encoder with SetEscapeHTML(false) leaves them alone, and
//     both escape " and \;
//   - each of these with any of its signs percent-encoded, see escapedWidth.
//
// The text is read once, however many secrets there are: forms are compared only
// where two bytes are the start of one.
type writtenForms struct {
	list []string
	// starting holds the forms by the first byte that a text can show for them.
	// A form that begins with a space is also under '+'.
	starting [256][]string
	// pairs has a bit for each two bytes that a text can show for the start of a form.
	// See pairBit.
	pairs [(1 << (byteBits + byteBits)) / wordBits]uint64
}

func newWrittenForms(secrets []string) *writtenForms {
	forms := &writtenForms{}
	seen := make(map[string]struct{}, len(secrets))
	add := func(form string) {
		if _, dup := seen[form]; !dup && form != "" {
			seen[form] = struct{}{}
			forms.add(form)
		}
	}
	for _, secret := range secrets {
		literals := []string{secret, html.EscapeString(secret)}
		// Two letters between line breaks would mask every word that has them.
		if line := strings.Join(strings.Fields(secret), " "); utf8.RuneCountInString(line) >= MinLearnedLength {
			literals = append(literals, line)
		}
		for _, literal := range literals {
			add(literal)
			add(jsonEscape(literal, true))
			add(jsonEscape(literal, false))
		}
		// A URL can keep "&" where it escapes the other signs that JSON or HTML
		// would, and is then written into either.
		add(strings.ReplaceAll(secret, "&", `\u0026`))
		add(strings.ReplaceAll(secret, "&", "&amp;"))
	}
	return forms
}

func (f *writtenForms) add(form string) {
	first := form[0]
	f.list = append(f.list, form)
	f.starting[first] = append(f.starting[first], form)
	f.addPairs(first, form[1:])
	if first == ' ' {
		f.starting['+'] = append(f.starting['+'], form)
		f.addPairs('+', form[1:])
	}
	if !isLetterOrDigit(first) {
		// Escaped once, and more than once.
		digits := hex.EncodeToString([]byte{first})
		f.addPair('%', digits[0])
		f.addPair('%', strings.ToUpper(digits)[0])
		f.addPair('%', '2')
	}
}

// addPairs adds first with each byte that a text can show for the start of rest.
func (f *writtenForms) addPairs(first byte, rest string) {
	if rest == "" {
		for second := range 1 << byteBits {
			f.addPair(first, byte(second))
		}
		return
	}
	f.addPair(first, rest[0])
	if !isLetterOrDigit(rest[0]) {
		f.addPair(first, '%')
	}
	if rest[0] == ' ' {
		f.addPair(first, '+')
	}
}

func (f *writtenForms) addPair(first, second byte) {
	word, bit := pairBit(first, second)
	f.pairs[word] |= bit
}

// canStart reports whether a secret can start with these two bytes of a text.
func (f *writtenForms) canStart(first, second byte) bool {
	word, bit := pairBit(first, second)
	return f.pairs[word]&bit != 0
}

const (
	byteBits = 8
	wordBits = 64
)

// pairBit returns the word of writtenForms.pairs that has the bit of two bytes,
// and that bit.
func pairBit(first, second byte) (uint16, uint64) {
	pair := uint16(first)<<byteBits | uint16(second)
	return pair / wordBits, 1 << (pair % wordBits)
}

// mask replaces each secret in text. Secrets that overlap are masked as one, so
// that no part of either stays readable.
func (f *writtenForms) mask(text string) string {
	var masked strings.Builder
	kept := 0
	for start, end := range f.spans(text) {
		masked.WriteString(text[kept:start])
		masked.WriteString(Mask)
		kept = end
	}
	if kept == 0 {
		return text
	}
	masked.WriteString(text[kept:])
	return masked.String()
}

// in reports whether text holds a secret.
func (f *writtenForms) in(text string) bool {
	for range f.spans(text) {
		return true
	}
	return false
}

// longest returns the length of the longest form, without the escapes of a URL.
func (f *writtenForms) longest() int {
	longest := 0
	for _, form := range f.list {
		longest = max(longest, len(form))
	}
	return longest
}

// spans yields where secrets start and end in text, in order and without overlap.
func (f *writtenForms) spans(text string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		start, end := 0, 0
		for at := range len(text) {
			if at+1 < len(text) && !f.canStart(text[at], text[at+1]) {
				continue
			}
			found := f.longestAt(text, at)
			if found < 0 {
				continue
			}
			if at >= end {
				if end > 0 && !yield(start, end) {
					return
				}
				start = at
			}
			end = max(end, found)
		}
		if end > 0 {
			yield(start, end)
		}
	}
}

// longestAt returns where the longest secret that starts at text[at] ends, or -1.
func (f *writtenForms) longestAt(text string, at int) int {
	end := -1
	for _, forms := range f.candidates(text[at:]) {
		for _, form := range forms {
			if strings.HasPrefix(text[at:], form) {
				end = max(end, at+len(form))
			}
			if after, rest := follow(text, at, form); rest == "" {
				end = max(end, after)
			}
		}
	}
	return end
}

// candidates returns the forms that can begin at the start of text.
func (f *writtenForms) candidates(text string) [2][]string {
	found := [2][]string{f.starting[text[0]]}
	if text[0] == '%' {
		if sign, width := escapedSign(text); width > 0 {
			found[1] = f.starting[sign]
		}
	}
	return found
}

// follow reads form from text[at:] as far as they agree. It returns where it
// stopped in text and what of form is left.
func follow(text string, at int, form string) (int, string) {
	for len(form) > 0 && at < len(text) {
		if text[at] == form[0] && form[0] != '%' {
			at, form = at+1, form[1:]
			continue
		}
		width := escapedWidth(text[at:], form)
		if width == 0 {
			break
		}
		at, form = at+width, form[1:]
	}
	return at, form
}

// escapedWidth returns how many bytes at the start of text write the first sign
// of form inside a URL, or 0 when they do not.
//
// Who writes a URL chooses which signs to escape and the case of the hex digits:
// url.QueryEscape, url.PathEscape, encodeURIComponent and the address bar all
// differ. An address inside the query of another one is escaped again, so that
// "/" is %2F, then %252F, then %25252F: a sign-in page carries the address that
// it was reached from like this (/login?next=…), and one sign-in can lead to
// another. A query writes a space as "+".
//
// Nobody escapes an ASCII letter or digit, so those are only ever themselves.
func escapedWidth(text, form string) int {
	switch sign := form[0]; {
	case sign == '%':
		// "%" itself is %25, so the "25" that form has after it are not escaping.
		if text[0] != '%' {
			return 0
		}
		return 1 + max(0, escapedPercents(text)-escapedPercents(form))
	case sign == ' ' && text[0] == '+':
		return 1
	case text[0] != '%':
		return 0
	default:
		written, width := escapedSign(text)
		if written == sign || written == '+' && sign == ' ' {
			return width
		}
		return 0
	}
}

// escapedSign reads the sign that text, which begins with "%", has in
// percent-encoding, however many times it was encoded. It returns '%' for
// anything that is not an escaped sign, with a width of 0.
func escapedSign(text string) (byte, int) {
	at := 1 + escapedPercents(text)
	var sign [1]byte
	end := at + hex.EncodedLen(len(sign))
	if len(text) < end {
		return '%', 0
	}
	if _, err := hex.Decode(sign[:], []byte(text[at:end])); err != nil || isLetterOrDigit(sign[0]) {
		return '%', 0
	}
	return sign[0], end
}

// escapedPercents returns the length of all "25" that follow the "%" at the
// start of text.
func escapedPercents(text string) int {
	length := 0
	for strings.HasPrefix(text[1+length:], "25") {
		length += 2
	}
	return length
}

func isLetterOrDigit(sign byte) bool {
	return '0' <= sign && sign <= '9' || 'a' <= sign && sign <= 'z' || 'A' <= sign && sign <= 'Z'
}

// safeCut moves a cut at n back to the start of every secret that straddles it,
// until none does.
func (f *writtenForms) safeCut(text string, n int) int {
	for start, end := range f.spans(text) {
		if start >= n {
			break
		}
		if end > n {
			return start
		}
	}
	return n
}

// minCutLength is the fewest characters of a secret that hideCut looks for.
// Fewer tell nothing, and would match in any text.
const minCutLength = 3

// hideCut masks each start of a secret that ends at an Ellipsis.
func (f *writtenForms) hideCut(text string) string {
	var masked strings.Builder
	kept := 0
	for at := 0; at < len(text); at++ {
		if end := f.cutAt(text, at); end > 0 {
			masked.WriteString(text[kept:at])
			masked.WriteString(Mask)
			kept = end
			at = end - 1
		}
	}
	return masked.String() + text[kept:]
}

// cutAt returns where the Ellipsis is that cuts a secret starting at text[at],
// or -1.
func (f *writtenForms) cutAt(text string, at int) int {
	for _, forms := range f.candidates(text[at:]) {
		for _, form := range forms {
			end, rest := follow(text, at, form)
			if len(form) <= minCutLength || len(form)-len(rest) < minCutLength {
				continue
			}
			end += cutEscape(text[end:])
			if strings.HasPrefix(text[end:], Ellipsis) {
				return end
			}
		}
	}
	return -1
}

// cutEscape returns the length of the escape at the start of text that a cut left
// incomplete, or 0.
func cutEscape(text string) int {
	if !strings.HasPrefix(text, "%") {
		return 0
	}
	length := 1 + escapedPercents(text)
	if length < len(text) && strings.IndexByte("0123456789abcdefABCDEF", text[length]) >= 0 {
		length++
	}
	if !strings.HasPrefix(text[length:], Ellipsis) {
		return 0
	}
	return length
}

// urlForms lists how Go writes secret inside a URL: url.Values.Encode writes a
// query value with a space as "+", other encoders write "%20", url.PathEscape
// escapes a path segment, '/' included, and url.URL.String escapes a whole
// path, keeping '/'. A secret with no character to escape yields itself.
func urlForms(secret string) []string {
	query := url.QueryEscape(secret)
	return []string{
		query,
		strings.ReplaceAll(query, "+", "%20"),
		url.PathEscape(secret),
		(&url.URL{Path: secret}).EscapedPath(),
	}
}
