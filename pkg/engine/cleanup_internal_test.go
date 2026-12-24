package engine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What ended the flow decides whether its cleanup goes on, even when the run's
// deadline has also passed by the time the always phase starts.
func TestAlwaysPhaseOutlivesOnlyTheRunDeadline(t *testing.T) {
	newRun := func(t *testing.T) context.Context {
		t.Helper()
		cleanup, cancelCleanup := context.WithTimeout(t.Context(), time.Minute)
		t.Cleanup(cancelCleanup)
		run, cancelRun := context.WithTimeout(cleanup, 20*time.Millisecond)
		t.Cleanup(cancelRun)
		return WithCleanupContext(run, cleanup)
	}

	t.Run("the run's deadline", func(t *testing.T) {
		run := newRun(t)
		<-run.Done()
		ctx, end := alwaysPhaseContext(run)
		require.NoError(t, ctx.Err())
		end()
		require.Error(t, ctx.Err(), "nothing outlives the phase")
	})
	t.Run("an earlier timeout of the step", func(t *testing.T) {
		run := newRun(t)
		step, cancel := context.WithTimeout(run, time.Millisecond)
		defer cancel()
		<-run.Done()
		ctx, end := alwaysPhaseContext(step)
		defer end()
		assert.Error(t, ctx.Err())
	})
	t.Run("a cancellation of the step", func(t *testing.T) {
		run := newRun(t)
		step, cancel := context.WithCancel(run)
		cancel()
		<-run.Done()
		ctx, end := alwaysPhaseContext(step)
		defer end()
		assert.Error(t, ctx.Err())
	})
	t.Run("a cleanup without a bound is refused", func(t *testing.T) {
		run, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		<-run.Done()
		ctx, end := alwaysPhaseContext(WithCleanupContext(run, context.Background()))
		defer end()
		assert.Error(t, ctx.Err())
	})
}
