package redact

import (
	"encoding/hex"
	"html"
	"iter"
	"net/url"
	"slices"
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
// where two bytes are the start of one, and what forms begin with in common is
// compared once.
type writtenForms struct {
	list []string
	// starting holds the forms by the first byte that a text can show for them, in
	// order. A form that begins with a space is also under '+'.
	starting [256][]startingForm
	// pairs has a bit for each two bytes that a text can show for the start of a form.
	// See pairBit.
	pairs [(1 << (byteBits + byteBits)) / wordBits]uint64
}

// startingForm is one form of writtenForms.starting.
type startingForm struct {
	text string
	// shared is how many bytes the form begins with in common with the one before
	// it. See sharedStart.
	shared int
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
		// Where such a secret ends in "%" or "%2" and a digit follows it, its escaped
		// form reads as one that was escaped more often.
		if strings.Contains(secret, "%") {
			literals = append(literals, urlForms(secret)...)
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
	for _, group := range forms.starting {
		sortForms(group)
	}
	return forms
}

func sortForms(forms []startingForm) {
	slices.SortFunc(forms, func(a, b startingForm) int { return strings.Compare(a.text, b.text) })
	for i := 1; i < len(forms); i++ {
		forms[i].shared = sharedStart(forms[i-1].text, forms[i].text)
	}
}

// sharedStart returns how many bytes a and b begin with in common and read alike.
// A "%" reads by the "25" that follow it, so one that may have more of them in only
// one of the two does not count.
func sharedStart(a, b string) int {
	shared := 0
	for shared < min(len(a), len(b)) && a[shared] == b[shared] {
		shared++
	}
	last := strings.LastIndexByte(b[:shared], '%')
	if last >= 0 && shared < last+1+escapedPercents(b[last:shared])+len("25") {
		return last
	}
	return shared
}

func (f *writtenForms) add(form string) {
	first := form[0]
	f.list = append(f.list, form)
	f.starting[first] = append(f.starting[first], startingForm{text: form})
	f.addPairs(first, form[1:])
	if first == ' ' {
		f.starting['+'] = append(f.starting['+'], startingForm{text: form})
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

// longest returns the length of the longest form when each of its signs takes
// signWidth bytes.
func (f *writtenForms) longest(signWidth int) int {
	longest := 0
	for _, form := range f.list {
		length := 0
		for i := range len(form) {
			if isLetterOrDigit(form[i]) {
				length++
			} else {
				length += signWidth
			}
		}
		longest = max(longest, length)
	}
	return longest
}

// A text in which a long secret nearly repeats at every byte, such as a page of one
// letter and a secret of the same letter, would take time by the length of both. The
// rest of a text that takes more than stepsPerByte is masked whole. A secret of fewer
// characters than that cannot reach it alone, and minSteps lets short texts pass.
const (
	stepsPerByte = 64
	minSteps     = 1 << 20
)

// spans yields where secrets start and end in text, in order and without overlap.
func (f *writtenForms) spans(text string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		start, end := 0, 0
		for at, found := range f.found(text) {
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

// found yields each place in text where a secret starts, and where the longest one
// that starts there ends.
func (f *writtenForms) found(text string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		steps := max(minSteps, stepsPerByte*len(text))
		passed := make([]int, passedSigns)
		for at := range len(text) {
			if at+1 < len(text) && !f.canStart(text[at], text[at+1]) {
				continue
			}
			end, taken := f.longestAt(text, at, passed)
			if steps -= taken; steps < 0 {
				yield(at, len(text))
				return
			}
			if end >= 0 && !yield(at, end) {
				return
			}
		}
	}
}

// passedSigns is how many signs of what forms begin with in common are compared once.
const passedSigns = 256

// longestAt returns where the longest secret that starts at text[at] ends, or -1,
// and how many signs it compared. It keeps in passed where text is after each of the
// first signs of a form.
func (f *writtenForms) longestAt(text string, at int, passed []int) (int, int) {
	end, steps := -1, 0
	for _, forms := range f.candidates(text[at:]) {
		passed[0] = at
		agreed := 0 // How many signs of the form before this one text agrees with.
		for _, form := range forms {
			if form.shared > agreed {
				continue // It differs from text where the one before it does.
			}
			from := min(form.shared, len(passed)-1)
			after, rest := follow(text, passed[from], form.text[from:], passed[from:])
			agreed = len(form.text) - len(rest)
			steps += agreed - from
			if rest == "" {
				end = max(end, after)
			}
			// A "%" of the secret is itself also where text has a "25" after it.
			if strings.HasPrefix(text[at:], form.text) {
				end = max(end, at+len(form.text))
			}
		}
	}
	return end, steps
}

// candidates returns the forms that can begin at the start of text.
func (f *writtenForms) candidates(text string) [2][]startingForm {
	found := [2][]startingForm{f.starting[text[0]]}
	if text[0] == '%' {
		if sign, width := escapedSign(text); width > 0 {
			found[1] = f.starting[sign]
		}
	}
	return found
}

// follow reads form from text[at:] as far as they agree. It returns where it
// stopped in text and what of form is left. passed gets where text is after each
// sign of form, as far as it has room.
func follow(text string, at int, form string, passed []int) (int, string) {
	for read := 0; ; read++ {
		if read < len(passed) {
			passed[read] = at
		}
		if form == "" || at == len(text) {
			return at, form
		}
		width := 1
		if text[at] != form[0] || form[0] == '%' {
			width = escapedWidth(text[at:], form)
		}
		if width == 0 {
			return at, form
		}
		at, form = at+width, form[1:]
	}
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
		if at+1 < len(text) && !f.canStart(text[at], text[at+1]) {
			continue
		}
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
			end, rest := follow(text, at, form.text, nil)
			if len(form.text) <= minCutLength || len(form.text)-len(rest) < minCutLength {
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
