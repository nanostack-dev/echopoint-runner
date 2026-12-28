package redact

import (
	"bytes"
	"errors"
	"io"
	"unicode/utf8"
)

// searchChunk is how much of a file MayHold reads at once.
const searchChunk = 1 << 20

// MayHold reports whether a file of node nodeID can hold a secret of the run. A file is given to
// others as it is, so this is true also for a file in which a secret cannot be found: one that is
// not plain text, such as a picture or a ZIP file, and any file when a secret of the run is known
// by name only. A secret in an encoding that Text does not know, such as Base64, is not found.
func (r *Redactor) MayHold(nodeID string, content io.Reader) (bool, error) {
	set := r.load()
	if set == nil || len(set.secrets)+len(set.withheld)+len(set.sealed) == 0 {
		return false, nil
	}
	if len(set.withheld) > 0 || r.Sealed(nodeID) {
		return true, nil
	}
	longest := 0
	if len(set.bodyForms) > 0 { // The longest comes first.
		longest = len(set.bodyForms[0])
	}
	// What is kept of a chunk for the next one: a secret, or a character, can stand on both.
	keep := max(longest, utf8.UTFMax)
	buffer := make([]byte, keep+searchChunk)
	held, checked, first := 0, 0, true
	for {
		n, err := io.ReadFull(content, buffer[held:])
		ended := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if err != nil && !ended {
			return false, err
		}
		text := buffer[:held+n]
		// A PDF can be all ASCII, and its texts are still encoded.
		if first && bytes.HasPrefix(text, []byte("%PDF-")) {
			return true, nil
		}
		end := len(text)
		if !ended {
			end = lastWholeRune(text)
		}
		if !utf8.Valid(text[checked:end]) || bytes.IndexByte(text[checked:end], 0) >= 0 || set.found(text) {
			return true, nil
		}
		if ended {
			return false, nil
		}
		from := len(text) - keep
		held, checked, first = copy(buffer, text[from:]), end-from, false
	}
}

func (set *secretSet) found(text []byte) bool {
	for _, form := range set.bodyForms {
		if form != "" && bytes.Contains(text, []byte(form)) {
			return true
		}
	}
	return false
}

// lastWholeRune returns where a character begins that the end of text cuts, or its length.
func lastWholeRune(text []byte) int {
	for i := len(text) - 1; i >= max(len(text)-utf8.UTFMax, 0); i-- {
		if utf8.RuneStart(text[i]) {
			if utf8.FullRune(text[i:]) {
				break
			}
			return i
		}
	}
	return len(text)
}
