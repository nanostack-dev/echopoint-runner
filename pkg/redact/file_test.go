package redact_test

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

func TestMayHold(t *testing.T) {
	const secret = `s3cr&t "é" value`
	const chunk = 1 << 20
	known := func() *redact.Redactor {
		return redact.New(map[string]any{"token": secret}, []string{"token"})
	}
	fill := func(n int) string { return strings.Repeat("x", n) }
	for name, tt := range map[string]struct {
		content string
		want    bool
	}{
		"an empty file":                        {"", false},
		"text without the secret":              {"id,name\n1,Café\n", false},
		"the secret":                           {"token," + secret + "\n", true},
		"the secret in JSON":                   {`{"token":"s3cr\u0026t \"é\" value"}`, true},
		"the secret in an address":             {"https://x.test/?t=s3cr%26t+%22%C3%A9%22+value", true},
		"the secret in an address in another":  {"/login?next=%2F%3Ft%3Ds3cr%2526t%2B%2522%25C3%25A9%2522%2Bvalue", true},
		"a picture":                            {"\x89PNG\r\n\x1a\n\x00\x00", true},
		"UTF-16":                               {"i\x00d\x00", true},
		"a PDF of ASCII only":                  {"%PDF-1.4\n1 0 obj", true},
		"a large text":                         {fill(3*chunk + 7), false},
		"the secret at the end of a large one": {fill(3*chunk) + secret, true},
		"a large text of long characters":      {"x" + strings.Repeat("€", chunk), false},
		"a wrong byte late in a large one":     {fill(2*chunk+5) + "\xff" + fill(10), true},
		"a character that never ends":          {fill(chunk) + "\xe2\x82", true},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := known().MayHold("ui", strings.NewReader(tt.content))
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
	// Wherever the ends of the chunks are, a secret on two of them is found.
	for _, written := range []string{secret, "s3cr%252526t%25252B%25252522%252525C3%252525A9%25252522%252Bvalue"} {
		for at := chunk - 5; at < chunk+350; at += 7 {
			got, err := known().MayHold("ui", strings.NewReader(fill(at)+written+fill(chunk)))
			require.NoError(t, err)
			require.True(t, got, "%s at %d", written, at)
		}
	}
}

func TestMayHold_WhatTheRunKnows(t *testing.T) {
	none := &redact.Redactor{}
	got, err := none.MayHold("ui", strings.NewReader("\x00picture"))
	require.NoError(t, err)
	assert.False(t, got, "a run without a secret keeps every file")

	short := &redact.Redactor{}
	short.Withhold("mint", "pin")
	got, err = short.MayHold("ui", strings.NewReader("plain"))
	require.NoError(t, err)
	assert.True(t, got, "a secret that is masked by name only cannot be found")

	sealed := &redact.Redactor{}
	sealed.Seal("mint")
	got, err = sealed.MayHold("ui", strings.NewReader("plain"))
	require.NoError(t, err)
	assert.False(t, got, "another node is sealed")

	broken := errors.New("the disk is gone")
	_, err = redact.New(map[string]any{"t": "long-secret"}, []string{"t"}).MayHold("ui", iotest.ErrReader(broken))
	require.ErrorIs(t, err, broken)
}
