package engine

import (
	"context"
	"errors"
)

type cleanupScopeKey struct{}

// cleanupScope pairs the context the main phase runs on with the one that
// bounds the always phase after it.
type cleanupScope struct {
	run     context.Context
	cleanup context.Context
}

// WithCleanupContext lets the always steps of a run on ctx continue after ctx
// reaches its deadline, until cleanup is done. A run ctx that ends for another
// reason, such as a lost lease, still stops them. The flows a loop, poll or
// module step runs inherit it. A nil cleanup changes nothing.
func WithCleanupContext(ctx, cleanup context.Context) context.Context {
	if cleanup == nil {
		return ctx
	}
	return context.WithValue(ctx, cleanupScopeKey{}, cleanupScope{run: ctx, cleanup: cleanup})
}

// alwaysPhaseContext returns the context the always phase of a flow running on
// base uses. It keeps the values of base and outlives base only when the run's
// own deadline ended it: a poll's timeout_ms still ends its body. The caller
// calls the returned function once the phase is over.
func alwaysPhaseContext(base context.Context) (context.Context, context.CancelFunc) {
	scope, ok := base.Value(cleanupScopeKey{}).(cleanupScope)
	if !ok {
		return base, func() {}
	}

	ctx, cancel := context.WithCancelCause(context.WithoutCancel(base))
	cancelDeadline := context.CancelFunc(func() {})
	if deadline, bounded := scope.cleanup.Deadline(); bounded {
		ctx, cancelDeadline = context.WithDeadline(ctx, deadline)
	}
	stopAtCleanupEnd := cancelWith(scope.cleanup, cancel, func() bool { return true })
	stopAtBaseEnd := cancelWith(base, cancel, func() bool {
		return !errors.Is(scope.run.Err(), context.DeadlineExceeded)
	})

	// Nested flows compare against this phase: once it runs, only its own end
	// is the end of the run.
	nested := context.WithValue(ctx, cleanupScopeKey{}, cleanupScope{run: ctx, cleanup: scope.cleanup})
	return nested, func() {
		stopAtBaseEnd()
		stopAtCleanupEnd()
		cancelDeadline()
		cancel(nil)
	}
}

// cancelWith calls cancel when source ends and applies agrees. A source that
// already ended cancels before cancelWith returns, so no step starts on it.
func cancelWith(source context.Context, cancel context.CancelCauseFunc, applies func() bool) func() bool {
	end := func() {
		if applies() {
			cancel(context.Cause(source))
		}
	}
	if source.Err() != nil {
		end()
		return func() bool { return true }
	}
	return context.AfterFunc(source, end)
}
