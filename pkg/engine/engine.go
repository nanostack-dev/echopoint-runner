package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

type Options struct {
	Observer        ExecutionObserver
	ModuleResolver  spi.ModuleResolver
	ModuleCallStack []string
	DynamicVars     spi.DynamicResolver
	// Ctx is the request-scoped context propagated to every node execution for
	// cancellation/deadlines. Nil is treated as context.Background().
	Ctx context.Context
	// EmptyInputs names the initial inputs that are optional inputs left empty in
	// the flow this one is a loop or poll body of.
	EmptyInputs map[string]bool
	// Middleware wraps each node's execution (retry/timeout/tracing). Outermost first.
	Middleware []Middleware
}

type FlowEngine struct {
	flow           flow.Flow
	nodeEdgeOutput map[node.AnyNode][]node.AnyNode
	nodeEdgeSource map[node.AnyNode][]node.AnyNode
	nodeEdgeInput  map[node.AnyNode]int
	// failureOnly holds, per source ID, the targets that source reaches only
	// through failure edges (on_failure). Such an edge is live only when the
	// source fails.
	failureOnly     map[string]map[string]bool
	nodeMap         map[string]node.AnyNode
	observer        ExecutionObserver
	moduleResolver  spi.ModuleResolver
	moduleCallStack []string
	dynamicVars     spi.DynamicResolver
	ctx             context.Context
	emptyInputs     map[string]bool
	middleware      []Middleware
}

type moduleExecutor struct {
	resolver    spi.ModuleResolver
	callStack   []string
	ctx         context.Context
	dynamicVars spi.DynamicResolver
}

// ExecuteModule runs a nested module flow. Every failure it returns is caused by
// the referenced flow's definition (missing flow_id, a module cycle, or a flow
// that fails to parse/validate) rather than a fault in the runner, so each is
// returned as a spi.UserError. This keeps the node executor logging them at
// debug — the same way it treats input-validation failures — instead of error,
// which would otherwise inflate error metrics and trip error-rate alerts on a
// user's invalid flow definition.
func (e moduleExecutor) ExecuteModule(request spi.ModuleExecutionRequest) (*spi.FlowExecutionResult, error) {
	trimmedFlowID := strings.TrimSpace(request.FlowID)
	if trimmedFlowID == "" {
		return nil, spi.NewUserError("MODULE_FLOW_ID_REQUIRED", "module flow_id is required", nil)
	}
	if !request.InlineBody && slices.Contains(e.callStack, trimmedFlowID) {
		cycle := append(append([]string{}, e.callStack...), trimmedFlowID)
		return nil, spi.NewUserError(
			"MODULE_CYCLE_DETECTED",
			fmt.Sprintf("module cycle detected: %s", strings.Join(cycle, " -> ")),
			nil,
		)
	}

	parsedFlow, err := flow.ParseFromJSONWithOptions(request.FlowDefinition, flow.ParseOptions{
		AllowedInitialInputKeys: sortedInputKeys(request.Inputs),
		AllowInputNodes:         request.AllowContractNodes,
		AllowOutputNodes:        request.AllowContractNodes,
	})
	if err != nil {
		return nil, spi.NewUserError("MODULE_FLOW_PARSE_FAILED", "parse module flow", err)
	}

	ctx := e.ctx
	if request.Ctx != nil {
		ctx = request.Ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// The result of a loop, a poll or a module has no results of the nodes inside, so nobody
	// could see their videos, or the names of the files that they download.
	ctx = node.WithBrowserVideos(ctx, nil)
	ctx = node.WithBrowserDownloads(ctx, nil)
	ctx = node.WithBrowserDownloadStore(ctx, nil)
	// A run_tests node is known to Echopoint by its id, which is unique only among
	// the steps at the top level of the flow.
	ctx = node.WithTestBatches(ctx, nil)
	return ExecuteFlowDefinition(*parsedFlow, request.Inputs, &Options{
		ModuleResolver:  e.resolver,
		ModuleCallStack: append(append([]string{}, e.callStack...), trimmedFlowID),
		Ctx:             ctx,
		// Propagate dynamic vars so module request nodes resolve {{$runId}} etc.
		DynamicVars: e.dynamicVars,
		EmptyInputs: request.EmptyInputs,
	})
}

func NewFlowEngine(flowInstance flow.Flow, options *Options) (*FlowEngine, error) {
	if options == nil {
		options = &Options{}
	}
	nodeMap := make(map[string]node.AnyNode, len(flowInstance.Nodes))
	nodeEdgeOutput := make(map[node.AnyNode][]node.AnyNode)
	nodeEdgeSource := make(map[node.AnyNode][]node.AnyNode)
	nodeEdgeInput := make(map[node.AnyNode]int)

	log.Debug().
		Str("flowName", flowInstance.Name).
		Str("flowVersion", flowInstance.Version).
		Int("nodeCount", len(flowInstance.Nodes)).
		Int("edgeCount", len(flowInstance.Edges)).
		Msg("Initializing flow engine")

	for _, nodeInstance := range flowInstance.Nodes {
		nodeMap[nodeInstance.GetID()] = nodeInstance
		nodeEdgeInput[nodeInstance] = 0
		nodeEdgeOutput[nodeInstance] = nil
		nodeEdgeSource[nodeInstance] = nil
		log.Debug().
			Str("flowName", flowInstance.Name).
			Str("nodeID", nodeInstance.GetID()).
			Str("nodeType", string(nodeInstance.GetType())).
			Msg("Registered node")
	}

	for _, edge := range flowInstance.Edges {
		sourceNode := nodeMap[edge.Source]
		targetNode := nodeMap[edge.Target]
		if sourceNode == nil {
			err := fmt.Errorf(
				"source node %s not found in edge to node %s", edge.Source,
				edge.Target,
			)
			log.Error().
				Str("flowName", flowInstance.Name).
				Str("edgeID", edge.ID).
				Str("sourceNodeID", edge.Source).
				Str("targetNodeID", edge.Target).
				Err(err).
				Msg("Failed to initialize flow engine: source node not found")
			return nil, err
		}
		if targetNode == nil {
			err := fmt.Errorf(
				"target node %s not found in edge to node %s", edge.Target,
				edge.Source,
			)
			log.Error().
				Str("flowName", flowInstance.Name).
				Str("edgeID", edge.ID).
				Str("sourceNodeID", edge.Source).
				Str("targetNodeID", edge.Target).
				Err(err).
				Msg("Failed to initialize flow engine: target node not found")
			return nil, err
		}
		nodeEdgeOutput[sourceNode] = append(nodeEdgeOutput[sourceNode], targetNode)
		nodeEdgeSource[targetNode] = append(nodeEdgeSource[targetNode], sourceNode)
		nodeEdgeInput[targetNode]++
		log.Debug().
			Str("flowName", flowInstance.Name).
			Str("edgeID", edge.ID).
			Str("sourceNodeID", edge.Source).
			Str("targetNodeID", edge.Target).
			Str("edgeType", string(edge.Type)).
			Msg("Registered edge")
	}

	observer := ExecutionObserver(NoopObserver{})
	if options.Observer != nil {
		observer = ensureSynchronizedObserver(options.Observer)
	}

	log.Info().
		Str("flowName", flowInstance.Name).
		Str("flowVersion", flowInstance.Version).
		Int("nodeCount", len(flowInstance.Nodes)).
		Int("edgeCount", len(flowInstance.Edges)).
		Msg("Flow engine initialized successfully")

	return &FlowEngine{
		flow:            flowInstance,
		nodeEdgeOutput:  nodeEdgeOutput,
		nodeEdgeSource:  nodeEdgeSource,
		nodeEdgeInput:   nodeEdgeInput,
		failureOnly:     failureOnlyEdges(flowInstance),
		nodeMap:         nodeMap,
		observer:        observer,
		moduleResolver:  options.ModuleResolver,
		moduleCallStack: slices.Clone(options.ModuleCallStack),
		dynamicVars:     options.DynamicVars,
		ctx:             options.Ctx,
		emptyInputs:     options.EmptyInputs,
		middleware:      options.Middleware,
	}, nil
}

func (engine *FlowEngine) Execute(initialInputs map[string]any) (
	*spi.FlowExecutionResult, error,
) {
	return ExecuteFlowDefinition(engine.flow, initialInputs, &Options{
		Observer:        engine.observer,
		ModuleResolver:  engine.moduleResolver,
		ModuleCallStack: slices.Clone(engine.moduleCallStack),
		DynamicVars:     engine.dynamicVars,
		Ctx:             engine.ctx,
		EmptyInputs:     engine.emptyInputs,
		Middleware:      engine.middleware,
	})
}

func ExecuteFlowDefinition(
	flowInstance flow.Flow,
	initialInputs map[string]any,
	options *Options,
) (*spi.FlowExecutionResult, error) {
	if options == nil {
		options = &Options{}
	}
	startTime := time.Now()
	result := &spi.FlowExecutionResult{
		ExecutionResults: make(map[string]spi.AnyResult),
		FinalOutputs:     make(map[string]any),
		Success:          false,
	}

	if validateErr := validateModuleGraph(
		flowInstance,
		options.ModuleResolver,
		options.ModuleCallStack,
		append(slices.Collect(maps.Keys(initialInputs)), slices.Collect(maps.Keys(flowInstance.InitialInputs))...),
	); validateErr != nil {
		errMsg := validateErr.Error()
		errCode := "FLOW_VALIDATION_FAILED"
		result.Error = validateErr
		result.ErrorMsg = &errMsg
		result.ErrorCode = &errCode
		result.DurationMS = time.Since(startTime).Milliseconds()
		return result, validateErr
	}

	flowEngine, err := NewFlowEngine(flowInstance, options)
	if err != nil {
		return nil, err
	}

	log.Info().
		Str("flowName", flowEngine.flow.Name).
		Str("flowVersion", flowEngine.flow.Version).
		Int("totalNodes", len(flowEngine.flow.Nodes)).
		Int("totalEdges", len(flowEngine.flow.Edges)).
		Msg("Starting flow execution")

	flowEngine.observer.FlowStarted(FlowStartedEvent{
		FlowName:  flowEngine.flow.Name,
		StartedAt: startTime,
	})

	if len(flowEngine.nodeEdgeInput) == 0 {
		result.Error = errors.New("no nodes to execute")
		result.DurationMS = time.Since(startTime).Milliseconds()
		flowEngine.observer.FlowFinished(FlowFinishedEvent{
			FlowName:   flowEngine.flow.Name,
			StartedAt:  startTime,
			FinishedAt: time.Now(),
			DurationMs: result.DurationMS,
			Result:     result,
		})
		log.Error().
			Str("flowName", flowEngine.flow.Name).
			Err(result.Error).
			Int64("durationMS", result.DurationMS).
			Msg("Flow execution failed: no nodes to execute")
		return result, result.Error
	}

	execErr := flowEngine.executeNodes(initialInputs, result, startTime)
	flowEngine.observer.FlowFinished(FlowFinishedEvent{
		FlowName:   flowEngine.flow.Name,
		StartedAt:  startTime,
		FinishedAt: time.Now(),
		DurationMs: result.DurationMS,
		Result:     result,
	})

	return result, execErr
}

func sortedInputKeys(inputs map[string]any) []string {
	keys := make([]string, 0, len(inputs))
	for key := range inputs {
		trimmed := strings.TrimSpace(key)
		if trimmed == "" {
			continue
		}
		keys = append(keys, trimmed)
	}
	sort.Strings(keys)
	return keys
}

// emptyInputRefs returns the references that name an optional input left empty:
// those of the flow this one is a body of, and those its input node declares.
// A dotted name whose first segment is a node here reads that node instead.
func (engine *FlowEngine) emptyInputRefs(flowInputs map[string]any) map[string]bool {
	refs := make(map[string]bool)
	addFlowInput := func(name string) {
		nodeID, _, dotted := strings.Cut(name, ".")
		if _, isNode := engine.nodeMap[nodeID]; !dotted || !isNode {
			refs[name] = true
		}
	}
	for name := range engine.emptyInputs {
		addFlowInput(name)
	}
	for _, candidate := range engine.flow.Nodes {
		inputNode, ok := node.AsInputNode(candidate)
		if !ok {
			continue
		}
		// A step before the input step can fail or route around it. The flow input
		// is then read without it, so its null stays an ordinary one.
		alwaysRuns := engine.nodeEdgeInput[candidate] == 0
		for _, name := range inputNode.EmptyInputs(flowInputs) {
			if alwaysRuns {
				addFlowInput(name)
			}
			refs[inputNode.GetID()+"."+name] = true
		}
	}
	return refs
}

// validateInputs checks that all required inputs for a node are available in
// allOutputs. Several can be missing: the error names the first in name order,
// so the same run gives the same message.
func (engine *FlowEngine) validateInputs(
	nodeToExecute node.AnyNode, allOutputs spi.OutputView,
) error {
	missing := engine.collectMissingInputs(nodeToExecute, allOutputs)
	if len(missing) == 0 {
		return nil
	}
	return errors.New(engine.missingInputMessage(nodeToExecute, slices.Min(missing), allOutputs))
}

// missingInputMessage says which value the node needs and what should have
// given it: a run input, or an earlier step's output.
func (engine *FlowEngine) missingInputMessage(
	nodeToExecute node.AnyNode, ref string, allOutputs spi.OutputView,
) string {
	needs := fmt.Sprintf("Step %q needs {{%s}}, but ", engine.nodeDisplayName(nodeToExecute.GetID()), ref)
	sourceNodeID, outputKey, err := resolveDataRef(ref, allOutputs)
	if err != nil {
		return needs + err.Error()
	}
	if sourceNodeID != "" {
		source := engine.nodeDisplayName(sourceNodeID)
		switch {
		case allOutputs.HasNode(sourceNodeID):
			return needs + fmt.Sprintf("step %q gave no output %q", source, outputKey)
		case engine.nodeMap[sourceNodeID] != nil:
			return needs + fmt.Sprintf("step %q did not run before it", source)
		default:
			return needs + fmt.Sprintf("the run has no step or input %q", source)
		}
	}
	root, found := flowInputRoot(ref, allOutputs)
	if !found {
		return needs + fmt.Sprintf("the run has no input %q", ref)
	}
	return needs + fmt.Sprintf("the run input %q has no %q", root, strings.TrimPrefix(ref, root+"."))
}

// assembleInputs gathers inputs for a node from previous outputs.
func (engine *FlowEngine) assembleInputs(
	nodeToExecute node.AnyNode, allOutputs spi.OutputView,
) map[string]any {
	inputs := make(map[string]any)

	for _, inputKey := range nodeToExecute.InputSchema() {
		sourceNodeID, outputKey, _ := resolveDataRef(inputKey, allOutputs)
		value, _ := lookupOutput(allOutputs, sourceNodeID, outputKey)
		// Store with full reference key (e.g., "create-user.userId")
		inputs[inputKey] = value
	}

	return inputs
}

// resolveDataRef reads "a.b" as output b of node a, unless no node a has run
// and the reference names a flow input, such as the launch-injected
// webhook.url or a path into one, such as a loop's item.id.
func resolveDataRef(ref string, allOutputs spi.OutputView) (string, string, error) {
	sourceNodeID, outputKey, err := parseDataRef(ref)
	if err != nil || sourceNodeID == "" || allOutputs.HasNode(sourceNodeID) {
		return sourceNodeID, outputKey, err
	}
	// The flow input owns a path rooted at it even when a field is missing,
	// so the miss is reported as a missing input, not as a skipped step.
	if _, found := flowInputRoot(ref, allOutputs); found {
		return "", ref, nil
	}
	return sourceNodeID, outputKey, nil
}

// lookupOutput reads an output, or a dotted path into one such as
// accounts.0.id, through the same rules as template resolution.
func lookupOutput(allOutputs spi.OutputView, nodeID, outputKey string) (any, bool) {
	return node.LookupPath(outputKey, func(key string) (any, bool) {
		return allOutputs.Get(nodeID, key)
	})
}

// parseDataRef parses input references in two formats:
// 1. "nodeId.outputKey" - refers to output from a specific node
// 2. "variableName" - refers to initial input variable (sourceNodeID will be empty string "").
func parseDataRef(ref string) (string, string, error) {
	const (
		refSeparator = "."
		partCount    = 2
	)
	parts := strings.SplitN(ref, refSeparator, partCount)
	if len(parts) == partCount {
		// Format: "nodeId.outputKey"
		return parts[0], parts[1], nil
	}
	if len(parts) == 1 {
		// Format: "variableName" - initial input
		return "", parts[0], nil
	}
	return "", "", fmt.Errorf(
		"invalid reference format, expected 'nodeId.outputKey' or 'variableName', got '%s'", ref,
	)
}

// failureOnlyEdges returns, per source ID, the targets reached only through
// failure edges. A pair that also has a normal or success edge is left out, so
// that edge keeps the target live whatever the source's outcome.
func failureOnlyEdges(flowInstance flow.Flow) map[string]map[string]bool {
	failure := make(map[string]map[string]bool)
	other := make(map[string]map[string]bool)
	for _, e := range flowInstance.Edges {
		byType := other
		if e.IsFailure() {
			byType = failure
		}
		if byType[e.Source] == nil {
			byType[e.Source] = make(map[string]bool)
		}
		byType[e.Source][e.Target] = true
	}
	for source, targets := range failure {
		for target := range targets {
			if other[source][target] {
				delete(targets, target)
			}
		}
	}
	return failure
}
