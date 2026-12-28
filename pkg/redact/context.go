package redact

import (
	"context"
	"io"
	"strings"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

type learnerKey struct{}

// WithLearner returns ctx carrying r, so code running anywhere under it,
// including nested module, loop and poll bodies, can add secret outputs to the
// run's redaction with LearnOutput.
func WithLearner(ctx context.Context, r *Redactor) context.Context {
	if r == nil {
		return ctx
	}
	return context.WithValue(ctx, learnerKey{}, r)
}

// LearnOutput adds a secret output to the Redactor ctx carries, and does
// nothing when ctx carries none. See Redactor.LearnOutput.
func LearnOutput(ctx context.Context, nodeID, name string, value any) {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		r.LearnOutput(nodeID, name, value)
	}
}

// LearnSecret masks texts by value in the Redactor ctx carries. See Redactor.LearnSecret.
func LearnSecret(ctx context.Context, texts ...string) {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		r.LearnSecret(texts...)
	}
}

// LearnDocument masks a whole text by value in the Redactor ctx carries, and keeps it from
// Watch. See Redactor.LearnDocument.
func LearnDocument(ctx context.Context, text string) {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		r.LearnDocument(text)
	}
}

// Withhold masks an output by name in the Redactor ctx carries.
func Withhold(ctx context.Context, nodeID, name string) {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		r.Withhold(nodeID, name)
	}
}

// Seal reduces the report of node nodeID, in the Redactor ctx carries, to the
// fields that cannot carry a value that masking by value would miss. See
// Redactor.Seal.
func Seal(ctx context.Context, nodeID string) {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		r.Seal(nodeID)
	}
}

// Sealed reports whether the Redactor ctx carries reduces the report of node nodeID.
func Sealed(ctx context.Context, nodeID string) bool {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	return ok && r.Sealed(nodeID)
}

// Watch gives add the values that the Redactor ctx carries masks by value, now and as
// the run learns them, until the caller calls the function that it returns. It is for a
// program that must hide them itself, such as a browser that takes pictures. See
// Redactor.Watch.
func Watch(ctx context.Context, add func(secrets ...string)) func() {
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		return r.Watch(add)
	}
	return func() {}
}

// Hides reports whether the Redactor ctx carries would change text: it holds a
// secret value of the run.
func Hides(ctx context.Context, text string) bool {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	return ok && r.Text(text) != text
}

// Withheld reports whether the Redactor ctx carries masks ref by name. See
// Redactor.Withheld.
func Withheld(ctx context.Context, ref string) bool {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	return ok && r.Withheld(ref)
}

// HasSecrets reports whether the Redactor ctx carries knows any secret of the run, also one
// that it can mask by name only. It is for what cannot be masked at all, such as a video.
func HasSecrets(ctx context.Context) bool {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	if !ok {
		return false
	}
	set := r.load()
	return set != nil && len(set.secrets)+len(set.withheld)+len(set.sealed) > 0
}

// MayHold reports whether a file of node nodeID can hold a secret that the Redactor ctx carries.
// See Redactor.MayHold.
func MayHold(ctx context.Context, nodeID string, content io.Reader) (bool, error) {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	if !ok {
		return false, nil
	}
	return r.MayHold(nodeID, content)
}

// ErrorMessage returns spi.SafeErrorMessage(err) masked by the Redactor ctx
// carries, for a log line. A UserError message can quote a value a node
// compared, such as an assertion's actual value, and logs are written outside
// the reporting boundary that masks results.
func ErrorMessage(ctx context.Context, err error) string {
	message := spi.SafeErrorMessage(err)
	if r, ok := ctx.Value(learnerKey{}).(*Redactor); ok {
		return r.Text(message)
	}
	return message
}

// SafeCut returns the length to cut s to, at most n, so that no secret the
// Redactor ctx carries straddles the cut: a cut inside a secret moves back to
// where it starts. Reports are masked later by value, and a secret cut in two
// would leave its first part readable. Without a Redactor it returns n.
func SafeCut(ctx context.Context, s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	if !ok {
		return n
	}
	if set := r.load(); set != nil {
		return set.forms.safeCut(s, n)
	}
	return n
}

// Ellipsis ends a text that was cut.
const Ellipsis = "…"

// HideCut masks the start of a secret that stands before an Ellipsis. Whoever cut
// the text did not know the secret, and masking by value finds only whole ones.
func HideCut(ctx context.Context, s string) string {
	r, ok := ctx.Value(learnerKey{}).(*Redactor)
	if !ok || !strings.Contains(s, Ellipsis) {
		return s
	}
	if set := r.load(); set != nil {
		return set.forms.hideCut(s)
	}
	return s
}
