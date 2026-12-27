package node

import (
	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Output represents a named output with an associated extractor. A secret
// output's value is masked in every result and progress event reported after
// the node extracts it, wherever the value appears, including module outputs
// that re-export it.
type Output struct {
	Name      string                  `json:"name"`
	Extractor extractors.AnyExtractor `json:"extractor"`
	Secret    bool                    `json:"secret,omitempty"`
}

// BaseNode contains common fields and behavior shared across all node types.
// All specific node types (RequestNode, DelayNode, AssertionNode, etc.) should embed BaseNode.
type BaseNode struct {
	ID          string               `json:"id"`
	DisplayName string               `json:"display_name"`
	NodeType    spi.Kind             `json:"type"`
	RunWhen     spi.RunWhen          `json:"run_when,omitempty"`
	Assertions  []CompositeAssertion `json:"assertions"`
	Outputs     []Output             `json:"outputs"`
}

func (bn *BaseNode) base() *BaseNode {
	return bn
}

// GetID returns the unique identifier for this node.
func (bn *BaseNode) GetID() string {
	return bn.ID
}

// GetDisplayName returns the display name for this node.
func (bn *BaseNode) GetDisplayName() string {
	return bn.DisplayName
}

// GetType returns the type of this node (request, delay, assertion, etc.)
func (bn *BaseNode) GetType() spi.Kind {
	return bn.NodeType
}

func (bn *BaseNode) GetRunWhen() spi.RunWhen {
	if bn.RunWhen == "" {
		return spi.RunWhenOnSuccess
	}
	return bn.RunWhen
}

// GetAssertions returns the list of assertions to validate during execution
// Assertions should be evaluated before extractions.
func (bn *BaseNode) GetAssertions() []CompositeAssertion {
	return bn.Assertions
}

// GetOutputs returns the list of extractions to perform on the response/data
// Outputs should be evaluated after assertions pass.
func (bn *BaseNode) GetOutputs() []Output {
	return bn.Outputs
}
