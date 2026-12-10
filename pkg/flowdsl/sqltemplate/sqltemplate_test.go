package sqltemplate_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/sqltemplate"
)

func TestLower(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
		args []any
	}{
		{
			name: "value in code",
			in:   "INSERT INTO accounts (email) VALUES ({{signup.email}}) RETURNING id",
			want: "INSERT INTO accounts (email) VALUES ($1) RETURNING id",
			args: []any{"{{signup.email}}"},
		},
		{
			name: "typed template keeps its braces",
			in:   "SELECT * FROM t WHERE tags && {{{signup.tags}}}",
			want: "SELECT * FROM t WHERE tags && $1",
			args: []any{"{{{signup.tags}}}"},
		},
		{
			name: "repeated template reuses its placeholder",
			in:   "SELECT {{a.id}}, {{b.id}}, {{a.id}}",
			want: "SELECT $1, $2, $1",
			args: []any{"{{a.id}}", "{{b.id}}"},
		},
		{
			name: "literal with a template is one value",
			in:   "SELECT * FROM kv WHERE key = 'user:{{signup.id}}' AND owner = {{signup.id}}",
			want: "SELECT * FROM kv WHERE key = $1 AND owner = $2",
			args: []any{"user:{{signup.id}}", "{{signup.id}}"},
		},
		{
			name: "doubled quote in a literal with a template",
			in:   "SELECT 'it''s {{x}}'",
			want: "SELECT $1",
			args: []any{"it's {{x}}"},
		},
		{
			name: "cast after a template",
			in:   "SELECT {{x}}::uuid, '{{y}}'::int",
			want: "SELECT $1::uuid, $2::int",
			args: []any{"{{x}}", "{{y}}"},
		},
		{
			name: "plain literals, names, comments and dollar bodies are copied",
			in:   "SELECT 'a{', \"Col\", $$ body $$, E'\\n' -- note\n/* c /* n */ */ , {{v}}",
			want: "SELECT 'a{', \"Col\", $$ body $$, E'\\n' -- note\n/* c /* n */ */ , $1",
			args: []any{"{{v}}"},
		},
		{
			name: "name with a dollar is not a placeholder",
			in:   "SELECT a$1 FROM t WHERE id = {{x}}",
			want: "SELECT a$1 FROM t WHERE id = $1",
			args: []any{"{{x}}"},
		},
		{
			name: "injection text stays a value",
			in:   "INSERT INTO t (v) VALUES ({{x}})",
			want: "INSERT INTO t (v) VALUES ($1)",
			args: []any{"{{x}}"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, args, err := sqltemplate.Lower(tt.in, nil)
			if err != nil {
				t.Fatalf("Lower: %v", err)
			}
			if got != tt.want {
				t.Errorf("statement\n got %q\nwant %q", got, tt.want)
			}
			if !reflect.DeepEqual(args, tt.args) {
				t.Errorf("args got %#v want %#v", args, tt.args)
			}
			if strings.Contains(got, "{{") {
				t.Errorf("a template survived: %q", got)
			}
		})
	}
}

func TestLowerNumberedStatementUnchanged(t *testing.T) {
	params := []any{"{{signup.email}}", float64(7)}
	got, args, err := sqltemplate.Lower("SELECT $1, $2", params)
	if err != nil || got != "SELECT $1, $2" || !reflect.DeepEqual(args, params) {
		t.Fatalf("got %q %#v %v", got, args, err)
	}
}

func TestLowerRefuses(t *testing.T) {
	tests := []struct {
		name   string
		in     string
		params []any
		want   string
		line   int
		column int
	}{
		{"both styles", "SELECT {{x}}", []any{1}, "not both", 1, 1},
		{"mixed placeholders", "SELECT $1, {{x}}", nil, "mixes $n", 1, 8},
		{"quoted name", "SELECT * FROM \"{{table}}\"", nil, "a quoted name", 1, 16},
		{"part of a name", "SELECT * FROM tbl_{{x}}", nil, "part of a name", 1, 19},
		{"name after", "SELECT {{x}}_suffix", nil, "part of a name", 1, 8},
		{"dollar body", "DO $$ BEGIN PERFORM {{x}}; END $$", nil, "a dollar-quoted body", 1, 21},
		{"tagged dollar body", "SELECT $fn$ {{x}} $fn$", nil, "a dollar-quoted body", 1, 13},
		{"escape string", "SELECT E'{{x}}'", nil, "an escape string", 1, 10},
		{"unicode string", "SELECT U&'{{x}}'", nil, "a Unicode string", 1, 11},
		{"line comment", "SELECT 1 -- {{x}}", nil, "a comment", 1, 13},
		{"block comment", "SELECT 1 /* {{x}} */", nil, "a comment", 1, 13},
		{"unclosed template", "SELECT {{x", nil, "no closing }}", 1, 8},
		{"unclosed template in a literal", "SELECT 'a {{x'", nil, "no closing }}", 1, 8},
		{"unclosed quote", "SELECT '{{x}}", nil, "never closed", 1, 8},
		{"second line", "SELECT 1\nFROM \"{{t}}\"", nil, "a quoted name", 2, 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := sqltemplate.Lower(tt.in, tt.params)
			var e *sqltemplate.Error
			if !errors.As(err, &e) {
				t.Fatalf("want *Error, got %v", err)
			}
			if !strings.Contains(e.Message, tt.want) || e.Line != tt.line || e.Column != tt.column {
				t.Errorf(
					"got %d:%d %q, want %d:%d containing %q",
					e.Line,
					e.Column,
					e.Message,
					tt.line,
					tt.column,
					tt.want,
				)
			}
		})
	}
}

// FuzzLower checks that a lowered statement never holds a template.
func FuzzLower(f *testing.F) {
	for _, seed := range []string{
		"SELECT {{a}}", "SELECT 'x{{a}}'", "SELECT $$ {{a}} $$", "SELECT \"{{a}}\"",
		"SELECT E'\\'{{a}}'", "/* /* {{a}} */ */", "SELECT {{{a}}} -- {{b}}",
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, _, err := sqltemplate.Lower(in, nil)
		if err == nil && strings.Contains(got, "{{") {
			t.Fatalf("template survived lowering: %q -> %q", in, got)
		}
	})
}
