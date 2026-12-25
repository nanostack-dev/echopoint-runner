package runner_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func TestRetry_RetriesUntilSuccess(t *testing.T) {
	calls := 0
	base := engine.NodeExecutor(func(spi.ExecutionContext) (spi.AnyResult, error) {
		calls++
		if calls < 3 {
			return nil, errors.New("boom")
		}
		return &node.DelayExecutionResult{}, nil
	})

	if _, err := runner.Retry(5)(base)(spi.ExecutionContext{}); err != nil {
		t.Fatalf("expected success after retries, got %v", err)
	}
	if calls != 3 {
		t.Errorf("expected 3 attempts, got %d", calls)
	}
}

func TestRetry_StopsOnCancelledContext(t *testing.T) {
	calls := 0
	base := engine.NodeExecutor(func(spi.ExecutionContext) (spi.AnyResult, error) {
		calls++
		return nil, errors.New("boom")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, _ = runner.Retry(5)(base)(spi.ExecutionContext{Ctx: ctx})
	if calls != 1 {
		t.Errorf("a cancelled context must stop retries after 1 attempt, got %d", calls)
	}
}
