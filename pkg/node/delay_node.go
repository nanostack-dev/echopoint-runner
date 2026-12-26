package node

import (
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog/log"
)

type DelayData struct {
	Duration int `json:"duration"` // Duration in milliseconds
}

// DelayNode is a typed node for delays.
type DelayNode struct {
	BaseNode

	Data DelayData `json:"data"`
}

// InputSchema returns empty as DelayNode doesn't need inputs.
func (n *DelayNode) InputSchema() []string {
	return []string{}
}

// OutputSchema returns empty as DelayNode doesn't produce outputs.
func (n *DelayNode) OutputSchema() []string {
	return []string{}
}

// Execute sleeps for the specified duration and returns a DelayExecutionResult.
func (n *DelayNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startTime := time.Now()
	delayMs := n.Data.Duration

	log.Debug().
		Str("nodeID", n.GetID()).
		Int("durationMS", delayMs).
		Msg("Starting delay node execution")

	// Wait for the delay, aborting early if the execution context is cancelled.
	timer := time.NewTimer(time.Duration(delayMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Context().Done():
		cancelErr := ctx.Context().Err()
		log.Warn().
			Str("nodeID", n.GetID()).
			Err(cancelErr).
			Msg("Delay node cancelled before completion")
		return &DelayExecutionResult{
			BaseExecutionResult: failedNodeBase(n.BaseNode, ctx.Inputs, cancelErr, failureDetails{
				Kind: spi.KindDelay, Code: "DELAY_CANCELLED", Message: "the run stopped before the delay ended",
			}),
			DelayMs:    int64(delayMs),
			DelayUntil: startTime.Add(time.Duration(delayMs) * time.Millisecond),
		}, cancelErr
	}

	result := &DelayExecutionResult{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    spi.KindDelay,
		Inputs:      ctx.Inputs,
		Outputs:     map[string]any{},
		ExecutedAt:  time.Now(),
		DelayMs:     int64(delayMs),
		DelayUntil:  startTime.Add(time.Duration(delayMs) * time.Millisecond),
	}

	log.Info().
		Str("nodeID", n.GetID()).
		Int64("delayMs", result.DelayMs).
		Msg("Delay node executed successfully")

	return result, nil
}

func (n *DelayNode) GetData() DelayData {
	return n.Data
}
