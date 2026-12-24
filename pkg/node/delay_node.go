package node

import (
	"fmt"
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

	// Validate that we have all required inputs
	for _, dep := range n.InputSchema() {
		if _, exists := ctx.Inputs[dep]; !exists {
			err := fmt.Errorf("missing required input: %s", dep)
			log.Error().
				Str("nodeID", n.GetID()).
				Str("missingInput", dep).
				Err(err).
				Msg("Delay node input validation failed")
			return nil, err
		}
	}

	log.Debug().
		Str("nodeID", n.GetID()).
		Int("durationMS", delayMs).
		Msg("Starting delay")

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

	// DelayNode typically doesn't produce outputs, but may pass through declared outputs
	outputs := make(map[string]any)
	for _, outputKey := range n.OutputSchema() {
		if val, exists := ctx.Inputs[outputKey]; exists {
			outputs[outputKey] = val
		}
	}

	result := &DelayExecutionResult{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    spi.KindDelay,
		Inputs:      ctx.Inputs,
		Outputs:     outputs,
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
