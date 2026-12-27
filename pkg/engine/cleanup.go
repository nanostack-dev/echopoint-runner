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
// reaches its deadline, until cleanup is done. ctx must derive from cleanup, and
// cleanup must have a deadline: runner.WithTimeLimit builds both. A run that
// ends for another reason, such as a lost lease, still stops its always steps.
// The flows a loop, poll or module step runs inherit it.
func WithCleanupContext(ctx, cleanup context.Context) context.Context {
	return context.WithValue(ctx, cleanupScopeKey{}, cleanupScope{run: ctx, cleanup: cleanup})
}

// alwaysPhaseContext returns the context the always phase of a flow running on
// base uses. It keeps the values of base and outlives base only when the run's
// own deadline ended it. The caller calls the returned function once the phase
// is over.
func alwaysPhaseContext(base context.Context) (context.Context, context.CancelFunc) {
	scope, scoped := base.Value(cleanupScopeKey{}).(cleanupScope)
	if !scoped {
		return base, func() {}
	}
	deadline, bounded := scope.cleanup.Deadline()
	if !bounded {
		return base, func() {}
	}

	timed, cancelDeadline := context.WithDeadline(context.WithoutCancel(base), deadline)
	ctx, cancel := context.WithCancelCause(timed)
	// The deadline of cleanup is the one of timed, so only a cancellation counts.
	stopAtCleanupEnd := cancelWith(scope.cleanup, cancel, func() bool {
		return errors.Is(scope.cleanup.Err(), context.Canceled)
	})
	stopAtBaseEnd := cancelWith(base, cancel, func() bool { return !endedByRunDeadline(base, scope.run) })

	// Nested flows compare against this phase: once it runs, only its own end
	// is the end of the run.
	nested := context.WithValue(ctx, cleanupScopeKey{}, cleanupScope{run: ctx, cleanup: scope.cleanup})
	return nested, func() {
		stopAtBaseEnd()
		stopAtCleanupEnd()
		cancel(nil)
		cancelDeadline()
	}
}

// endedByRunDeadline reports whether the deadline of run is what ended base,
// which derives from it. A poll's timeout_ms gives its body an earlier deadline,
// and that one still ends the body, cleanup included.
func endedByRunDeadline(base, run context.Context) bool {
	if !errors.Is(run.Err(), context.DeadlineExceeded) || !errors.Is(base.Err(), context.DeadlineExceeded) {
		return false
	}
	baseDeadline, _ := base.Deadline()
	runDeadline, _ := run.Deadline()
	return !baseDeadline.Before(runDeadline)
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
