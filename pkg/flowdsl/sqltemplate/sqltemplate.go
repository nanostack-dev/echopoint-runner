// Package sqltemplate turns a PostgreSQL statement that holds {{ }} template
// references into a statement with $1..$n placeholders and the ordered values
// to bind to them. A value is never placed in the SQL text: every template
// becomes a bound parameter, so the database receives it as data.
//
// A statement is written in one of two styles: numbered placeholders with
// separate params, or inline templates with no params. Lower returns a
// numbered statement unchanged and lowers an inline one.
package sqltemplate

import (
	"fmt"
	"strconv"
	"strings"
)

// Error reports why a statement cannot be lowered and where, as a 1-based line
// and column counted in characters.
type Error struct {
	Line    int
	Column  int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("line %d, column %d: %s", e.Line, e.Column, e.Message)
}

// HasTemplates reports whether a statement is written in the inline style.
func HasTemplates(statement string) bool {
	return strings.Contains(statement, "{{")
}

// Lower returns the statement with each template replaced by a placeholder and
// the values to bind, in placeholder order. A statement without templates is
// returned unchanged with its params. The rules:
//
//   - {{ref}} or {{{ref}}} in SQL code becomes $n, bound to the template text,
//     which the runner resolves like any param ({{{ref}}} keeps the type).
//   - The same template text used twice reuses its placeholder.
//   - A quoted literal that holds a template, such as 'user:{{id}}', becomes one
//     placeholder bound to the literal's text, so a quote in the value cannot
//     end the literal.
//   - A template inside a quoted identifier, a dollar-quoted body, an escape,
//     Unicode, bit or hex string, or a comment is refused, as is a template that
//     is part of a name (tbl_{{x}}) and a statement that mixes $n with templates.
func Lower(statement string, params []any) (string, []any, error) {
	if !HasTemplates(statement) {
		return statement, params, nil
	}
	if len(params) > 0 {
		return "", nil, &Error{
			Line: 1, Column: 1,
			Message: "use inline {{ }} values or $1, $2 with params, not both",
		}
	}
	l := lowerer{src: statement, slot: map[string]int{}}
	if err := l.run(); err != nil {
		return "", nil, err
	}
	return l.out.String(), l.args, nil
}

type lowerer struct {
	src  string
	pos  int
	out  strings.Builder
	args []any
	slot map[string]int
}

func (l *lowerer) bind(value string) string {
	n, ok := l.slot[value]
	if !ok {
		l.args = append(l.args, value)
		n = len(l.args)
		l.slot[value] = n
	}
	return "$" + strconv.Itoa(n)
}

func (l *lowerer) fail(at int, format string, a ...any) error {
	line, col := 1, 1
	for _, r := range l.src[:at] {
		if r == '\n' {
			line++
			col = 1
		} else {
			col++
		}
	}
	return &Error{Line: line, Column: col, Message: fmt.Sprintf(format, a...)}
}

func isIdentStart(b byte) bool {
	return b == '_' || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b >= 0x80
}

func isIdentChar(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9') || b == '$'
}

func (l *lowerer) prevIsIdent(at int) bool {
	return at > 0 && isIdentChar(l.src[at-1])
}

func (l *lowerer) run() error {
	for l.pos < len(l.src) {
		if err := l.step(); err != nil {
			return err
		}
	}
	return nil
}

func (l *lowerer) step() error {
	rest := l.src[l.pos:]
	c := rest[0]
	switch {
	case strings.HasPrefix(rest, "{{"):
		return l.template()
	case strings.HasPrefix(rest, "--"):
		return l.lineComment()
	case strings.HasPrefix(rest, "/*"):
		return l.blockComment()
	case c == '\'':
		return l.quoted()
	case c == '"':
		return l.quotedName()
	case c == '$' && !l.prevIsIdent(l.pos):
		return l.dollar()
	case isIdentStart(c) && !l.prevIsIdent(l.pos):
		return l.word()
	}
	l.out.WriteByte(c)
	l.pos++
	return nil
}

func (l *lowerer) lineComment() error {
	end := strings.IndexByte(l.src[l.pos:], '\n')
	if end < 0 {
		end = len(l.src) - l.pos
	}
	return l.copyRefusing(l.pos+end, "a comment")
}

func (l *lowerer) blockComment() error {
	end, err := l.blockCommentEnd()
	if err != nil {
		return err
	}
	return l.copyRefusing(end, "a comment")
}

func (l *lowerer) quotedName() error {
	end, err := l.doubledQuoteEnd(l.pos, '"')
	if err != nil {
		return err
	}
	return l.copyRefusing(end, "a quoted name")
}

// template lowers one {{ref}} or {{{ref}}} in SQL code.
func (l *lowerer) template() error {
	start := l.pos
	closing := "}}"
	if strings.HasPrefix(l.src[start:], "{{{") {
		closing = "}}}"
	}
	end := strings.Index(l.src[start+len(closing):], closing)
	if end < 0 {
		return l.fail(start, "this {{ has no closing %s", closing)
	}
	end += start + 2*len(closing)
	if l.prevIsIdent(start) || (end < len(l.src) && isIdentChar(l.src[end])) {
		return l.fail(start, "a template cannot be part of a name; a value can only replace a whole value")
	}
	l.out.WriteString(l.bind(l.src[start:end]))
	l.pos = end
	return nil
}

// word copies a keyword or name, and the quoted string that follows a string
// prefix (E'..', U&'..', B'..', X'..', U&"..").
func (l *lowerer) word() error {
	start := l.pos
	end := start
	for end < len(l.src) && isIdentChar(l.src[end]) {
		end++
	}
	name := l.src[start:end]
	lower := strings.ToLower(name)
	if end < len(l.src) {
		next := l.src[end]
		switch {
		case next == '\'' && (lower == "e" || lower == "b" || lower == "x" || lower == "n"):
			kind := map[string]string{"e": "an escape string", "b": "a bit string", "x": "a hex string", "n": "a national string"}[lower]
			if lower == "n" {
				l.out.WriteString(name)
				l.pos = end
				return l.quoted()
			}
			stop, err := l.prefixedStringEnd(end, lower == "e")
			if err != nil {
				return err
			}
			return l.copyRefusing(stop, kind)
		case lower == "u" && strings.HasPrefix(l.src[end:], "&'"):
			stop, err := l.doubledQuoteEnd(end+1, '\'')
			if err != nil {
				return err
			}
			return l.copyRefusing(stop, "a Unicode string")
		case lower == "u" && strings.HasPrefix(l.src[end:], "&\""):
			stop, err := l.doubledQuoteEnd(end+1, '"')
			if err != nil {
				return err
			}
			return l.copyRefusing(stop, "a quoted name")
		}
	}
	l.out.WriteString(name)
	l.pos = end
	return nil
}

// quoted copies a standard string literal, or binds the whole literal as one
// value when it holds a template.
func (l *lowerer) quoted() error {
	start := l.pos
	end, err := l.doubledQuoteEnd(start, '\'')
	if err != nil {
		return err
	}
	literal := l.src[start:end]
	if !strings.Contains(literal, "{{") {
		l.out.WriteString(literal)
		l.pos = end
		return nil
	}
	inner := strings.ReplaceAll(literal[1:len(literal)-1], "''", "'")
	if err := checkTemplatesClosed(inner); err != nil {
		return l.fail(start, "%s", err.Error())
	}
	l.out.WriteString(l.bind(inner))
	l.pos = end
	return nil
}

func checkTemplatesClosed(text string) error {
	for i := 0; i < len(text); {
		open := strings.Index(text[i:], "{{")
		if open < 0 {
			return nil
		}
		open += i
		closing := "}}"
		if strings.HasPrefix(text[open:], "{{{") {
			closing = "}}}"
		}
		end := strings.Index(text[open+len(closing):], closing)
		if end < 0 {
			return fmt.Errorf("this {{ has no closing %s", closing)
		}
		i = open + len(closing) + end + len(closing)
	}
	return nil
}

// dollar copies a $n placeholder (refused next to templates), a dollar-quoted
// body, or a lone $.
func (l *lowerer) dollar() error {
	start := l.pos
	rest := l.src[start+1:]
	if rest != "" && rest[0] >= '0' && rest[0] <= '9' {
		return l.fail(start, "this statement mixes $n placeholders with inline {{ }} values; use one style")
	}
	tagEnd := 0
	for tagEnd < len(rest) && rest[tagEnd] != '$' {
		b := rest[tagEnd]
		if !isIdentStart(b) && (tagEnd == 0 || b < '0' || b > '9') {
			l.out.WriteByte('$')
			l.pos++
			return nil
		}
		tagEnd++
	}
	if tagEnd == len(rest) {
		l.out.WriteByte('$')
		l.pos++
		return nil
	}
	tag := l.src[start : start+tagEnd+2]
	body := strings.Index(l.src[start+len(tag):], tag)
	if body < 0 {
		return l.fail(start, "this %s body has no closing %s", tag, tag)
	}
	return l.copyRefusing(start+len(tag)+body+len(tag), "a dollar-quoted body")
}

// copyRefusing copies src[pos:end] when it holds no template.
func (l *lowerer) copyRefusing(end int, what string) error {
	segment := l.src[l.pos:end]
	if i := strings.Index(segment, "{{"); i >= 0 {
		return l.fail(l.pos+i, "%s cannot hold a template; move the value out of it", what)
	}
	l.out.WriteString(segment)
	l.pos = end
	return nil
}

// doubledQuoteEnd returns the index after a literal opened at start whose quote
// is escaped by doubling it.
func (l *lowerer) doubledQuoteEnd(start int, quote byte) (int, error) {
	for i := start + 1; i < len(l.src); i++ {
		if l.src[i] != quote {
			continue
		}
		if i+1 < len(l.src) && l.src[i+1] == quote {
			i++
			continue
		}
		return i + 1, nil
	}
	return 0, l.fail(start, "this quote is never closed")
}

// prefixedStringEnd returns the index after a string whose opening quote is at
// quote; backslash escapes apply when escapes is true.
func (l *lowerer) prefixedStringEnd(quote int, escapes bool) (int, error) {
	for i := quote + 1; i < len(l.src); i++ {
		switch l.src[i] {
		case '\\':
			if escapes {
				i++
			}
		case '\'':
			if i+1 < len(l.src) && l.src[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, nil
		}
	}
	return 0, l.fail(quote, "this quote is never closed")
}

func (l *lowerer) blockCommentEnd() (int, error) {
	depth := 0
	for i := l.pos; i < len(l.src)-1; i++ {
		switch {
		case l.src[i] == '/' && l.src[i+1] == '*':
			depth++
			i++
		case l.src[i] == '*' && l.src[i+1] == '/':
			depth--
			i++
			if depth == 0 {
				return i + 1, nil
			}
		}
	}
	return 0, l.fail(l.pos, "this comment is never closed")
}
