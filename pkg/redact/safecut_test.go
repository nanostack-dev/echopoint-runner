package redact_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

func TestSafeCut_MovesACutInsideASecretToWhereItStarts(t *testing.T) {
	r := redact.NewFromSources(redact.Source{
		Inputs: map[string]any{"a": "SECRET-ONE", "b": "xxSECRET"}, SecretKeys: []string{"a", "b"},
	})
	ctx := redact.WithLearner(context.Background(), r)
	text := "0123456789SECRET-ONE tail"

	assert.Equal(t, 10, redact.SafeCut(ctx, text, 14), "inside the secret")
	assert.Equal(t, 10, redact.SafeCut(ctx, text, 10), "at its start")
	assert.Equal(t, 20, redact.SafeCut(ctx, text, 20), "at its end")
	assert.Equal(t, 5, redact.SafeCut(ctx, text, 5), "before it")
	assert.Equal(t, len(text), redact.SafeCut(ctx, text, 100), "past the end")
	// Moving back into a second secret moves back again.
	assert.Equal(t, 2, redact.SafeCut(ctx, "..xxSECRET-ONE", 12))
	assert.Equal(t, 14, redact.SafeCut(context.Background(), text, 14), "no redactor")
}
