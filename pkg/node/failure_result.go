package node

import (
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// failureDetails is chosen by each node's error policy, not inferred here.
type failureDetails struct {
	Kind    spi.Kind
	Code    string
	Message string
}

func failedNodeBase(n BaseNode, inputs map[string]any, err error, details failureDetails) spi.BaseExecutionResult {
	// These codes name the cause better than the node's generic failure code.
	if userErr, ok := spi.AsUserError(err); ok &&
		(userErr.Code == httpcall.LimitExceededCode || userErr.Code == TemplateValueMissingCode) {
		details.Code = userErr.Code
		details.Message = userErr.Message
	}
	return spi.BaseExecutionResult{
		NodeID:      n.ID,
		DisplayName: n.DisplayName,
		NodeType:    details.Kind,
		Inputs:      inputs,
		Outputs:     nil,
		Error:       err,
		ErrorMsg:    &details.Message,
		ErrorCode:   &details.Code,
		ExecutedAt:  time.Now(),
	}
}
