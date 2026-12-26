package node

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sort"
	"strings"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog/log"
)

type ModuleData struct {
	FlowID         string            `json:"flow_id"`
	InputBindings  map[string]any    `json:"input_bindings,omitempty"`
	OutputBindings map[string]string `json:"output_bindings,omitempty"`
}

// ModuleNode executes another flow as a reusable nested module.
type ModuleNode struct {
	BaseNode

	Data ModuleData `json:"data"`
}

// AsModuleNode safely casts an AnyNode to a ModuleNode.
func AsModuleNode(candidate AnyNode) (*ModuleNode, bool) {
	moduleNode, ok := candidate.(*ModuleNode)
	return moduleNode, ok
}

func (n *ModuleNode) GetData() ModuleData {
	return n.Data
}

// InputSchema infers inputs from binding templates.
func (n *ModuleNode) InputSchema() []string {
	vars := (&SchemaInference{}).ExtractTemplateVariables(n.Data.InputBindings)
	sort.Strings(vars)
	return vars
}

// OutputSchema exposes the parent-visible outputs exported by the module node.
func (n *ModuleNode) OutputSchema() []string {
	keys := make([]string, 0, len(n.Data.OutputBindings))
	for key := range n.Data.OutputBindings {
		trimmed := strings.TrimSpace(key)
		if trimmed == "" {
			continue
		}
		keys = append(keys, trimmed)
	}
	sort.Strings(keys)
	return keys
}

func (n *ModuleNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startTime := time.Now()
	flowID := strings.TrimSpace(n.Data.FlowID)
	if flowID == "" {
		err := errors.New("module flow_id is required")
		return n.createErrorResult(ctx.Inputs, flowID, err, startTime, nil), err
	}
	if ctx.ModuleExecutor == nil {
		err := errors.New("module executor unavailable")
		return n.createErrorResult(ctx.Inputs, flowID, err, startTime, nil), err
	}

	// A run without referenced flows has no resolver; its module flow is as
	// missing as one absent from the referenced flows.
	var resolvedFlow spi.ResolvedModuleFlow
	ok := false
	if ctx.ModuleResolver != nil {
		resolvedFlow, ok = ctx.ModuleResolver.ResolveFlow(flowID)
	}
	if !ok {
		// Not a UserError: the control plane refuses to launch a run whose module
		// flow does not exist, so a missing one means it sent an incomplete snapshot.
		resolveErr := fmt.Errorf("referenced flow %q not found", flowID)
		return n.createErrorResult(ctx.Inputs, flowID, resolveErr, startTime, nil), resolveErr
	}

	moduleInputs, err := n.resolveModuleInputs(ctx)
	if err != nil {
		return n.createErrorResult(ctx.Inputs, flowID, err, startTime, nil), err
	}

	log.Debug().
		Str("nodeID", n.GetID()).
		Str("flowID", flowID).
		Int("moduleInputCount", len(moduleInputs)).
		Msg("Starting module node execution")

	childInputs := make(map[string]any, len(ctx.FlowInputs)+len(resolvedFlow.InputOverrides)+len(moduleInputs))
	maps.Copy(childInputs, ctx.FlowInputs)
	maps.Copy(childInputs, resolvedFlow.InputOverrides)
	maps.Copy(childInputs, moduleInputs)

	result, err := ctx.ModuleExecutor.ExecuteModule(spi.ModuleExecutionRequest{
		FlowID:             flowID,
		FlowDefinition:     resolvedFlow.FlowDefinition,
		Inputs:             childInputs,
		AllowContractNodes: true,
	})
	if err != nil {
		return n.createErrorResult(ctx.Inputs, flowID, err, startTime, result), err
	}

	exportedOutputs, err := n.exportOutputs(result)
	if err != nil {
		return n.createErrorResult(ctx.Inputs, flowID, err, startTime, result), err
	}
	n.withholdBoundOutputs(ctx.Context(), result)

	return &ModuleExecutionResult{
		NodeID:            n.GetID(),
		DisplayName:       n.GetDisplayName(),
		NodeType:          spi.KindModule,
		Inputs:            ctx.Inputs,
		Outputs:           exportedOutputs,
		ExecutedAt:        time.Now(),
		FlowID:            flowID,
		ChildFinalOutputs: cloneMap(result.FinalOutputs),
		DurationMs:        time.Since(startTime).Milliseconds(),
	}, nil
}

func (n *ModuleNode) resolveModuleInputs(ctx spi.ExecutionContext) (map[string]any, error) {
	resolver := NewTemplateResolverWithDynamics(ctx.Inputs, ctx.DynamicVars)
	resolved := make(map[string]any, len(n.Data.InputBindings))
	for key, value := range n.Data.InputBindings {
		trimmedKey := strings.TrimSpace(key)
		if trimmedKey == "" {
			return nil, errors.New("module input binding key cannot be empty")
		}
		// A null passed on as {{ref}} stays null rather than empty text, so the
		// called function applies its default or says that the input is required.
		if resolver.refersToNull(value) {
			resolved[trimmedKey] = nil
			continue
		}
		resolvedValue, err := resolver.Resolve(value)
		if err != nil {
			return nil, fmt.Errorf("resolve module input %q: %w", trimmedKey, err)
		}
		resolved[trimmedKey] = resolvedValue
	}
	return resolved, nil
}

func (n *ModuleNode) exportOutputs(result *spi.FlowExecutionResult) (map[string]any, error) {
	if len(n.Data.OutputBindings) == 0 && result != nil {
		outputs := make(map[string]any)
		for childNodeID, nodeRes := range result.ExecutionResults {
			if nodeRes == nil || nodeRes.GetNodeType() != spi.KindOutput {
				continue
			}
			if nodeRes.GetError() != nil {
				return nil, fmt.Errorf(
					"child output node %q failed: %w",
					childNodeID,
					nodeRes.GetError(),
				)
			}
			maps.Copy(outputs, nodeRes.GetOutputs())
		}
		return outputs, nil
	}
	outputs := make(map[string]any, len(n.Data.OutputBindings))
	for outputName, sourceRef := range n.Data.OutputBindings {
		trimmedOutputName := strings.TrimSpace(outputName)
		trimmedSourceRef := strings.TrimSpace(sourceRef)
		if trimmedOutputName == "" || trimmedSourceRef == "" {
			return nil, errors.New("module output bindings require non-empty names and references")
		}
		value, ok := result.FinalOutputs[trimmedSourceRef]
		if !ok {
			return nil, fmt.Errorf(
				"module output %q references unavailable child output %q",
				trimmedOutputName,
				trimmedSourceRef,
			)
		}
		outputs[trimmedOutputName] = value
	}
	return outputs, nil
}

// withholdBoundOutputs masks by name each module output bound to a child output
// masked by name. A value masked by value needs nothing: the same value is
// masked wherever it appears.
func (n *ModuleNode) withholdBoundOutputs(ctx context.Context, result *spi.FlowExecutionResult) {
	if len(n.Data.OutputBindings) == 0 && result != nil {
		for childNodeID, nodeRes := range result.ExecutionResults {
			if nodeRes == nil || nodeRes.GetNodeType() != spi.KindOutput {
				continue
			}
			for outputName := range nodeRes.GetOutputs() {
				if redact.Withheld(ctx, childNodeID+"."+outputName) {
					redact.Withhold(ctx, n.GetID(), outputName)
				}
			}
		}
		return
	}
	for outputName, sourceRef := range n.Data.OutputBindings {
		if redact.Withheld(ctx, strings.TrimSpace(sourceRef)) {
			redact.Withhold(ctx, n.GetID(), strings.TrimSpace(outputName))
		}
	}
}

func (n *ModuleNode) createErrorResult(
	inputs map[string]any,
	flowID string,
	err error,
	startedAt time.Time,
	childResult *spi.FlowExecutionResult,
) spi.AnyResult {
	errMsg := err.Error()
	errCode := "MODULE_FAILED"
	childOutputs := map[string]any{}
	if childResult != nil {
		childOutputs = cloneMap(childResult.FinalOutputs)
	}

	return &ModuleExecutionResult{
		BaseExecutionResult: failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindModule, Code: errCode, Message: errMsg,
		}),
		FlowID:            flowID,
		ChildFinalOutputs: childOutputs,
		DurationMs:        time.Since(startedAt).Milliseconds(),
	}
}

func cloneMap(source map[string]any) map[string]any {
	if len(source) == 0 {
		return map[string]any{}
	}
	cloned := make(map[string]any, len(source))
	maps.Copy(cloned, source)
	return cloned
}
