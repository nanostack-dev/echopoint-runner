package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

type executionState struct {
	allOutputs      map[string]map[string]any
	remainingInputs map[node.AnyNode]int
	executedCount   int
	result          *spi.FlowExecutionResult
	startTime       time.Time
	// failedNodes / skippedNodes track node IDs by terminal state so a skipped
	// node's reason can name the upstream step that caused it.
	// firstFailedName is the display name of the earliest failure, used when a
	// skip has no specific missing-input culprit.
	failedNodes  map[string]bool
	skippedNodes map[string]bool
	// failureCause maps a failed node, and every node skipped because of a
	// failure, to the steps that failed above it. A join below two failed
	// steps names both; the list is capped (see failedSteps).
	failureCause map[string]failedSteps
	// deadEdges records, per routing node (source ID), the set of successor IDs
	// the source routed AWAY from. A successor whose every predecessor edge is
	// dead (or whose predecessors were all skipped/failed) is itself skipped,
	// cascading the routing decision through the untaken subtree.
	deadEdges map[string]map[string]bool
	// routedAway holds the skipped nodes a branch routed every path away from,
	// so an always node below them is skipped too instead of running as cleanup.
	routedAway map[string]bool
	// emptyInputs is spi.ExecutionContext.EmptyInputs of every node; it does not
	// change while the flow runs.
	emptyInputs map[string]bool
}

type nodeRunResult struct {
	node   node.AnyNode
	result spi.AnyResult
	err    error
}

// missingInputsError is how an always node's goroutine reports that its inputs
// were not there; the scheduler turns it into a skipped or failed result.
type missingInputsError struct {
	err       error
	startedAt time.Time
}

func (e missingInputsError) Error() string { return e.err.Error() }

func (e missingInputsError) Unwrap() error { return e.err }

func (engine *FlowEngine) executeNodes(
	initialInputs map[string]any,
	result *spi.FlowExecutionResult,
	startTime time.Time,
) error {
	state := &executionState{
		allOutputs:      make(map[string]map[string]any),
		remainingInputs: make(map[node.AnyNode]int),
		executedCount:   0,
		result:          result,
		startTime:       startTime,
		failedNodes:     make(map[string]bool),
		skippedNodes:    make(map[string]bool),
		failureCause:    make(map[string]failedSteps),
		deadEdges:       make(map[string]map[string]bool),
		routedAway:      make(map[string]bool),
		emptyInputs:     engine.emptyInputRefs(initialInputs),
	}

	state.allOutputs[""] = initialInputs

	log.Debug().
		Str("flowName", engine.flow.Name).
		Int("initialInputCount", len(initialInputs)).
		Msg("Initialized flow execution with initial inputs")

	maps.Copy(state.remainingInputs, engine.nodeEdgeInput)

	// A flow that starts after its run ended, such as a module reached past the
	// deadline, did nothing, so it has nothing to clean up.
	cleanupCtx, endCleanup := engine.runContext(), context.CancelFunc(func() {})
	startedInTime := cleanupCtx.Err() == nil
	engine.runOnSuccessPhase(state)
	if startedInTime {
		cleanupCtx, endCleanup = alwaysPhaseContext(cleanupCtx)
	}
	defer endCleanup()
	engine.runAlwaysPhase(cleanupCtx, state)

	return engine.finalizeExecution(state)
}

// runOnSuccessPhase starts each node the moment its own predecessors finish,
// so a slow node (a delay, a long webhook wait) holds only its own successors.
// A failure skips the nodes downstream of it; every other branch keeps going.
func (engine *FlowEngine) runOnSuccessPhase(state *executionState) {
	scheduler := newPhaseScheduler(engine.runContext(), engine, state)
	for {
		engine.startReadyOnSuccessNodes(scheduler, state)
		if scheduler.idle() {
			return
		}
		finished := scheduler.next()
		engine.recordOnSuccessResults([]nodeRunResult{finished}, state)
	}
}

// startReadyOnSuccessNodes starts every ready node, and skips the ones whose
// every live predecessor edge was routed away (fully dead) or whose inputs
// name a skipped node. A skip unblocks its successors, so it repeats until no
// node changes.
func (engine *FlowEngine) startReadyOnSuccessNodes(scheduler *phaseScheduler, state *executionState) {
	for {
		skipped := false
		for _, readyNode := range scheduler.ready(spi.RunWhenOnSuccess) {
			// A node is skipped (rather than run) when it is fully dead OR when one
			// of its data inputs references the output of a node that was skipped
			// via routing/dead-edge. The latter is a cross-arm diamond join: the
			// join is reachable from a taken arm but templates an output from a
			// routed-away arm. Running it would hard-fail validateInputs and error
			// the whole flow; skipping it instead yields a graceful
			// dependency_skipped outcome.
			if causes := engine.upstreamFailures(readyNode, state); len(causes.names) > 0 {
				state.failureCause[readyNode.GetID()] = causes
				engine.recordSkippedNode(readyNode, state)
				skipped = true
				continue
			}
			if engine.isFullyDead(readyNode, state) ||
				engine.inputsReferenceSkippedNode(readyNode, state) {
				engine.recordSkippedNode(readyNode, state)
				skipped = true
				continue
			}
			scheduler.start(readyNode)
		}
		if !skipped {
			return
		}
	}
}

// upstreamFailures returns the failed steps that block n: every step that
// failed among its predecessors, or that skipped a predecessor because it
// failed, in the order the predecessors list them. Empty when no predecessor
// failed.
func (engine *FlowEngine) upstreamFailures(n node.AnyNode, state *executionState) failedSteps {
	var causes failedSteps
	for _, predecessor := range engine.nodeEdgeSource[n] {
		causes.add(state.failureCause[predecessor.GetID()])
	}
	return causes
}

// maxNamedFailures caps the failed steps one skip message names. Each skipped
// node copies the causes of its predecessors, so an uncapped list grows with
// (failed steps x skipped steps) in memory and in the reported results.
const maxNamedFailures = 3

// failedSteps names up to maxNamedFailures failed steps, each once, in the
// order the engine met them. more is set when at least one other failed step
// is not named. Build a value only through add and addName, starting from the
// zero value, so two nodes never share a names array that is appended to.
type failedSteps struct {
	names []string
	more  bool
}

// add merges other into f. When other has more steps than it names, so does
// the union: other names maxNamedFailures distinct steps plus another one.
func (f *failedSteps) add(other failedSteps) {
	for _, name := range other.names {
		f.addName(name)
	}
	if other.more {
		f.more = true
	}
}

func (f *failedSteps) addName(name string) {
	switch {
	case slices.Contains(f.names, name):
	case len(f.names) < maxNamedFailures:
		f.names = append(f.names, name)
	default:
		f.more = true
	}
}

// edgeDead reports whether the edge from predecessor to n can no longer carry
// execution: a branch routed away from it, or it is a failure edge (on_failure)
// whose source ended without failing. A failure edge stays live while its
// source is still pending, and when the source failed.
func (engine *FlowEngine) edgeDead(predecessor, n node.AnyNode, state *executionState) bool {
	predID, nodeID := predecessor.GetID(), n.GetID()
	if state.deadEdges[predID][nodeID] {
		return true
	}
	return engine.isFailureEdge(predID, nodeID) &&
		!engine.isPending(predecessor, state) &&
		!state.failedNodes[predID]
}

// isFailureEdge reports whether source reaches target only through failure
// edges.
func (engine *FlowEngine) isFailureEdge(sourceID, targetID string) bool {
	return engine.failureOnly[sourceID][targetID]
}

func (engine *FlowEngine) isPending(n node.AnyNode, state *executionState) bool {
	_, pending := state.remainingInputs[n]
	return pending
}

// isFullyDead reports whether a node can never run because routing/skip/failure
// eliminated all of its incoming paths. A node is fully dead when it has at
// least one predecessor AND every predecessor p satisfies: the edge p -> n is
// dead (edgeDead), or p was skipped, or p failed. Root nodes (no predecessors)
// are never dead.
func (engine *FlowEngine) isFullyDead(n node.AnyNode, state *executionState) bool {
	predecessors := engine.nodeEdgeSource[n]
	if len(predecessors) == 0 {
		return false
	}
	for _, predecessor := range predecessors {
		predID := predecessor.GetID()
		if engine.edgeDead(predecessor, n, state) || state.skippedNodes[predID] || state.failedNodes[predID] {
			continue
		}
		return false
	}
	return true
}

// inputsReferenceSkippedNode reports whether any of n's InputSchema data-refs
// point to a source node that was skipped (via routing/dead-edge). Such a source
// produced no output, so running n would hard-fail validateInputs and error the
// whole flow. We skip n instead, letting describeSkipCause classify it as
// dependency_skipped. Refs to initial inputs (empty source) and refs to nodes
// that produced output are ignored, so nodes with all inputs available still run.
func (engine *FlowEngine) inputsReferenceSkippedNode(n node.AnyNode, state *executionState) bool {
	var view spi.OutputView
	for _, inputKey := range n.InputSchema() {
		sourceNodeID, _, err := parseDataRef(inputKey)
		if err != nil || sourceNodeID == "" || !state.skippedNodes[sourceNodeID] {
			continue
		}
		// Resolve the reference the way input assembly will: a path rooted at
		// a flow input, such as a loop's {{account.id}}, does not depend on a
		// skipped step of the same name, unless that step published outputs.
		if view == nil {
			view = node.NewOutputView(state.allOutputs)
		}
		if resolvedNodeID, _, _ := resolveDataRef(inputKey, view); resolvedNodeID == "" {
			continue
		}
		return true
	}
	return false
}

// runAlwaysPhase runs the cleanup nodes once the main phase is done. An
// on_success node placed after an always node runs here too, once its own
// predecessors succeeded. The phase may outlive the run's deadline (see
// WithCleanupContext).
func (engine *FlowEngine) runAlwaysPhase(ctx context.Context, state *executionState) {
	scheduler := newPhaseScheduler(ctx, engine, state)
	for {
		engine.startReadyOnSuccessNodes(scheduler, state)
		if engine.skipRoutedAwayAlwaysNodes(scheduler, state) {
			continue
		}
		for _, readyNode := range scheduler.ready(spi.RunWhenAlways) {
			scheduler.start(readyNode)
		}
		if scheduler.idle() {
			// Nothing ready and nothing running: unblock always nodes whose
			// predecessors all ended, or stop.
			if !engine.resolveBlockedAlwaysNodes(scheduler, state) {
				return
			}
			continue
		}
		finished := scheduler.next()
		if finished.node.GetRunWhen() == spi.RunWhenOnSuccess {
			engine.recordOnSuccessResults([]nodeRunResult{finished}, state)
			continue
		}
		engine.recordAlwaysResults([]nodeRunResult{engine.settleAlwaysMissingInputs(finished, state)}, state)
	}
}

// skipRoutedAwayAlwaysNodes skips the ready always nodes a branch routed away
// from, reporting whether it skipped any.
func (engine *FlowEngine) skipRoutedAwayAlwaysNodes(scheduler *phaseScheduler, state *executionState) bool {
	skipped := false
	for _, readyNode := range scheduler.ready(spi.RunWhenAlways) {
		if engine.isRoutedAway(readyNode, state) {
			engine.recordSkippedNode(readyNode, state)
			skipped = true
		}
	}
	return skipped
}

// isRoutedAway reports whether every incoming path of n was routed away: each
// predecessor's edge to n is dead (a branch routed away from it, or it is a
// failure edge whose source did not fail), or the predecessor was itself
// routed away.
func (engine *FlowEngine) isRoutedAway(n node.AnyNode, state *executionState) bool {
	predecessors := engine.nodeEdgeSource[n]
	if len(predecessors) == 0 {
		return false
	}
	for _, predecessor := range predecessors {
		if !engine.edgeDead(predecessor, n, state) && !state.routedAway[predecessor.GetID()] {
			return false
		}
	}
	return true
}

// settleAlwaysMissingInputs ends an always node that found its inputs absent.
// It is skipped, unless it reads an output its producer never declares: that is
// a mistake in the flow, and skipping it would leave the run green with its
// resources in place. It runs on the scheduler, never in a node's goroutine,
// because finding the reason reads the execution state.
func (engine *FlowEngine) settleAlwaysMissingInputs(finished nodeRunResult, state *executionState) nodeRunResult {
	var missing missingInputsError
	if !errors.As(finished.err, &missing) {
		return finished
	}
	if ref, found := engine.undeclaredOutputRef(finished.node, state); found {
		outputView := node.NewOutputView(state.allOutputs)
		cause := errors.New(engine.missingInputMessage(finished.node, ref, outputView))
		result, err := engine.failMissingInput(finished.node, outputView, cause, missing.startedAt)
		return nodeRunResult{node: finished.node, result: result, err: err}
	}
	nodeID := finished.node.GetID()
	state.skippedNodes[nodeID] = true
	skipped := engine.createSkippedNodeResult(finished.node, missing.err, state)
	engine.observer.NodeFinished(NodeFinishedEvent{
		NodeID:      nodeID,
		DisplayName: finished.node.GetDisplayName(),
		NodeType:    finished.node.GetType(),
		StartedAt:   missing.startedAt,
		FinishedAt:  time.Now(),
		DurationMs:  time.Since(missing.startedAt).Milliseconds(),
		Result:      skipped,
	})
	return nodeRunResult{node: finished.node, result: skipped}
}

func (engine *FlowEngine) recordOnSuccessResults(completed []nodeRunResult, state *executionState) {
	for _, nodeResult := range completed {
		state.result.ExecutionResults[nodeResult.node.GetID()] = nodeResult.result
		if nodeResult.err != nil {
			if state.result.Error == nil {
				state.result.Error = nodeResult.err
			}
			engine.markNodeFailed(nodeResult.node, state)
		} else {
			state.executedCount++
		}

		if resultWithOutputs := nodeResult.result; resultWithOutputs != nil {
			engine.propagateNodeOutputs(nodeResult.node, resultWithOutputs, state)
		}

		// A routing node (e.g. branch) selects a subset of its successors; record
		// the untaken successor edges as dead so their subtrees get skipped. This
		// runs before markNodeComplete so successor input-counts stay consistent.
		if nodeResult.err == nil {
			engine.recordRoutingDecision(nodeResult.node, nodeResult.result, state)
		}
	}

	for _, nodeResult := range completed {
		engine.markNodeComplete(nodeResult.node, state)
	}
}

// recordRoutingDecision inspects a completed node's result for spi.RoutingResult
// and, when present, marks every successor edge the node routed AWAY from as
// dead. The engine then skips successors whose every incoming path is dead. The
// node is still marked complete normally so all successors are decremented and
// the scheduler's input counts stay consistent.
func (engine *FlowEngine) recordRoutingDecision(
	n node.AnyNode,
	result spi.AnyResult,
	state *executionState,
) {
	routing, ok := result.(spi.RoutingResult)
	if !ok {
		return
	}

	taken := make(map[string]bool)
	for _, target := range routing.RoutedTargets() {
		taken[target] = true
	}

	nodeID := n.GetID()
	for _, successor := range engine.nodeEdgeOutput[n] {
		successorID := successor.GetID()
		if taken[successorID] {
			continue
		}
		if state.deadEdges[nodeID] == nil {
			state.deadEdges[nodeID] = make(map[string]bool)
		}
		state.deadEdges[nodeID][successorID] = true
	}

	log.Debug().
		Str("flowName", engine.flow.Name).
		Str("nodeID", nodeID).
		Strs("routedTargets", routing.RoutedTargets()).
		Msg("Recorded routing decision; untaken successor edges marked dead")
}

func (engine *FlowEngine) recordAlwaysResults(completed []nodeRunResult, state *executionState) {
	for _, nodeResult := range completed {
		state.result.ExecutionResults[nodeResult.node.GetID()] = nodeResult.result
		if nodeResult.err == nil {
			state.executedCount++
		} else {
			if state.result.Error == nil {
				state.result.Error = nodeResult.err
			}
			engine.markNodeFailed(nodeResult.node, state)
		}
		if nodeResult.result != nil {
			engine.propagateNodeOutputs(nodeResult.node, nodeResult.result, state)
		}
		if nodeResult.err == nil {
			engine.recordRoutingDecision(nodeResult.node, nodeResult.result, state)
		}
	}

	for _, nodeResult := range completed {
		engine.markNodeComplete(nodeResult.node, state)
	}
}

// phaseScheduler starts nodes as their predecessors finish. Only the loop
// that owns it touches the execution state; a node's goroutine only runs the
// node and hands the result back on done.
type phaseScheduler struct {
	ctx      context.Context
	engine   *FlowEngine
	state    *executionState
	done     chan nodeRunResult
	inFlight map[node.AnyNode]bool
}

func newPhaseScheduler(ctx context.Context, engine *FlowEngine, state *executionState) *phaseScheduler {
	return &phaseScheduler{
		ctx:      ctx,
		engine:   engine,
		state:    state,
		done:     make(chan nodeRunResult, len(engine.flow.Nodes)),
		inFlight: make(map[node.AnyNode]bool),
	}
}

// ready lists, in flow order, the nodes of this phase whose predecessors all
// finished and that are not running yet.
func (s *phaseScheduler) ready(phase spi.RunWhen) []node.AnyNode {
	ready := make([]node.AnyNode, 0)
	for _, candidate := range s.engine.flow.Nodes {
		inputCount, pending := s.state.remainingInputs[candidate]
		if pending && inputCount == 0 && candidate.GetRunWhen() == phase && !s.inFlight[candidate] {
			ready = append(ready, candidate)
		}
	}
	return ready
}

// start runs n in its own goroutine against the outputs of every node that has
// finished so far.
func (s *phaseScheduler) start(n node.AnyNode) {
	s.inFlight[n] = true
	outputView := node.NewOutputView(s.state.allOutputs)
	go func() {
		result, err := s.engine.runNode(s.ctx, n, outputView, s.state.emptyInputs)
		s.done <- nodeRunResult{node: n, result: result, err: err}
	}()
}

func (s *phaseScheduler) idle() bool {
	return len(s.inFlight) == 0
}

// next blocks until a running node finishes.
func (s *phaseScheduler) next() nodeRunResult {
	finished := <-s.done
	delete(s.inFlight, finished.node)
	return finished
}

func (engine *FlowEngine) runNode(
	ctx context.Context,
	n node.AnyNode,
	outputView spi.OutputView,
	emptyInputs map[string]bool,
) (spi.AnyResult, error) {
	nodeID := n.GetID()
	displayName := n.GetDisplayName()
	nodeType := n.GetType()
	startedAt := time.Now()

	log.Debug().
		Str("flowName", engine.flow.Name).
		Str("nodeID", nodeID).
		Str("nodeType", string(nodeType)).
		Msg("Preparing node execution")

	if err := engine.validateInputs(n, outputView); err != nil {
		if n.GetRunWhen() == spi.RunWhenAlways {
			return nil, missingInputsError{err: err, startedAt: startedAt}
		}
		return engine.failMissingInput(n, outputView, err, startedAt)
	}

	inputs := engine.assembleInputs(n, outputView)

	log.Debug().
		Str("flowName", engine.flow.Name).
		Str("nodeID", nodeID).
		Str("nodeType", string(nodeType)).
		Int("inputCount", len(inputs)).
		Msg("Assembled inputs for node")

	engine.observer.NodeStarted(NodeStartedEvent{
		NodeID:      nodeID,
		DisplayName: displayName,
		NodeType:    nodeType,
		StartedAt:   startedAt,
	})

	nodeCtx, calls := nodeCallContext(ctx)
	executor := recoverPanic(n, chainMiddleware(evalExecutor(n), engine.middleware))
	result, err := executor(engine.buildExecutionContext(nodeCtx, inputs, outputView, emptyInputs))
	if err != nil && isNilResult(result) {
		result = failedResult(n, inputs, err)
	}
	if setter, ok := result.(httpCallSetter); ok && calls != nil {
		setter.SetHTTPCalls(calls.Groups())
	}
	learnSecretOutputs(nodeCtx, n, result)
	finishedAt := time.Now()
	if result != nil && !result.GetExecutedAt().IsZero() {
		finishedAt = result.GetExecutedAt()
	}
	durationMs := finishedAt.Sub(startedAt).Milliseconds()

	if err != nil {
		// Log by error kind: a UserError is a user-caused outcome (their target
		// endpoint erred, an assertion failed, invalid node input) already
		// reported back as a failed node result, so it logs at debug. Anything
		// else is treated as a genuine runner fault and logged at error.
		event := log.Error()
		if _, ok := spi.AsUserError(err); ok {
			event = log.Debug()
		}
		event.
			Str("flowName", engine.flow.Name).
			Str("nodeID", nodeID).
			Str("nodeType", string(nodeType)).
			Str("errorCode", spi.ErrorCode(err)).
			Str("error", redact.ErrorMessage(nodeCtx, err)).
			Msg("Node execution failed")
	} else {
		log.Info().
			Str("flowName", engine.flow.Name).
			Str("nodeID", nodeID).
			Str("nodeType", string(nodeType)).
			Int("outputCount", len(result.GetOutputs())).
			Msg("Node executed successfully")
	}

	engine.observer.NodeFinished(NodeFinishedEvent{
		NodeID:      nodeID,
		DisplayName: displayName,
		NodeType:    nodeType,
		StartedAt:   startedAt,
		FinishedAt:  finishedAt,
		DurationMs:  durationMs,
		Result:      result,
	})

	return result, err
}

// failMissingInput reports a node that cannot run because a value it reads is
// absent. It fails like any other step, with its start, its finish and a
// result, so the step shows why the run failed. The cause is the user's flow
// or its inputs, not a runner fault, so it is a UserError and logs at debug.
func (engine *FlowEngine) failMissingInput(
	n node.AnyNode,
	outputView spi.OutputView,
	missing error,
	startedAt time.Time,
) (spi.AnyResult, error) {
	userErr := spi.NewUserError("NODE_INPUT_VALIDATION_FAILED", missing.Error(), nil)
	log.Debug().
		Str("flowName", engine.flow.Name).
		Str("nodeID", n.GetID()).
		Str("nodeType", string(n.GetType())).
		Err(userErr).
		Msg("Node execution failed: input validation error")

	inputs := engine.assembleInputs(n, outputView)
	for _, inputKey := range engine.collectMissingInputs(n, outputView) {
		delete(inputs, inputKey)
	}
	result := failedResult(n, inputs, userErr)
	finishedAt := result.GetExecutedAt()

	engine.observer.NodeStarted(NodeStartedEvent{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    n.GetType(),
		StartedAt:   startedAt,
	})
	engine.observer.NodeFinished(NodeFinishedEvent{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    n.GetType(),
		StartedAt:   startedAt,
		FinishedAt:  finishedAt,
		DurationMs:  finishedAt.Sub(startedAt).Milliseconds(),
		Result:      result,
	})
	return result, userErr
}

// failedResult is the result of a node that failed without giving one. Every
// failed step needs a result: a transport reads the failure from it, and one
// that finds none reports the step as completed.
func failedResult(n node.AnyNode, inputs map[string]any, err error) spi.AnyResult {
	base := spi.BaseExecutionResult{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    n.GetType(),
		RunWhen:     n.GetRunWhen(),
		Inputs:      inputs,
		Outputs:     map[string]any{},
		ExecutedAt:  time.Now(),
	}
	base.Fail(err, nodeFailedCode)
	return newKindResult(base)
}

// isNilResult reports whether result holds nothing, a typed nil pointer from a
// node or a middleware included.
func isNilResult(result spi.AnyResult) bool {
	if result == nil {
		return true
	}
	value := reflect.ValueOf(result)
	return value.Kind() == reflect.Pointer && value.IsNil()
}

const (
	// nodeFailedCode is the code of a failure the node gave no code for.
	nodeFailedCode = "NODE_FAILED"
	// nodePanicMessage is all a user sees of a runner defect. The panic value
	// can quote what the node held, so it goes to the masked log only.
	nodePanicMessage = "the runner hit an internal error while it ran this step"
)

// recoverPanic turns a panic in a node into the failure of that node. A node
// runs in its own goroutine, where a panic would otherwise end the runner
// process and with it every other run it holds.
func recoverPanic(n node.AnyNode, next NodeExecutor) NodeExecutor {
	//nolint:nonamedreturns // the deferred recover sets what the panicking call returns
	return func(ec spi.ExecutionContext) (result spi.AnyResult, err error) {
		defer func() {
			cause := recover()
			if cause == nil {
				return
			}
			log.Error().
				Str("nodeID", n.GetID()).
				Str("nodeType", string(n.GetType())).
				Str("error", redact.ErrorMessage(ec.Context(), fmt.Errorf("panic: %v", cause))).
				Str("stack", redact.ErrorMessage(ec.Context(), errors.New(string(debug.Stack())))).
				Msg("Node panicked")
			result, err = nil, errors.New(nodePanicMessage)
		}()
		return next(ec)
	}
}

// learnSecretOutputs adds the values of the node's secret outputs to the run's
// redaction before the node's result is reported, so the node's own response
// and every later report carrying them are masked.
func learnSecretOutputs(ctx context.Context, n node.AnyNode, result spi.AnyResult) {
	if result == nil {
		return
	}
	produced := result.GetOutputs()
	var response extractors.ResponseContext
	if provider, ok := result.(node.AssertionContextProvider); ok {
		response = provider.AssertionContext()
	}
	for _, output := range n.GetOutputs() {
		if !output.Secret {
			continue
		}
		if value, ok := produced[output.Name]; ok {
			redact.LearnOutput(ctx, n.GetID(), output.Name, value)
			continue
		}
		// A node that failed before reporting this output (another extractor or
		// an assertion template erred) still reports the response carrying it.
		if response == nil || output.Extractor == nil {
			continue
		}
		if value, err := output.Extractor.Extract(response); err == nil {
			redact.LearnOutput(ctx, n.GetID(), output.Name, value)
		}
	}
}

// evalExecutor wraps a node's Execute so the engine-level assertion/output pass
// runs INSIDE the middleware chain. Wrapping it before chainMiddleware means
// retry middleware still re-runs the node when an assertion fails — the assertion
// failure is part of the executed unit, not a post-chain step.
func evalExecutor(n node.AnyNode) NodeExecutor {
	return func(ec spi.ExecutionContext) (spi.AnyResult, error) {
		res, execErr := n.Execute(ec)
		if execErr != nil || res == nil {
			return res, execErr
		}
		res, err := applyAssertionsAndOutputs(n, res, ec)
		releaseResponse(ec.Context(), n, res)
		return res, err
	}
}

// releaseResponse frees the response a node's assertions and outputs evaluated
// once nothing else reads it: each attempt of a retried node releases its own.
// Secret outputs are learned first, because a failed node's secret output can
// only be extracted from that response.
func releaseResponse(ctx context.Context, n node.AnyNode, res spi.AnyResult) {
	releaser, ok := res.(node.ResponseReleaser)
	if !ok {
		return
	}
	learnSecretOutputs(ctx, n, res)
	releaser.ReleaseResponse()
}

// applyAssertionsAndOutputs runs the uniform, engine-level assertion + output
// pass over a node's successful result. It is the single place assertions and
// outputs are evaluated for every node kind: a result opts in by implementing
// node.AssertionContextProvider and exposing a ResponseContext. Results that do
// not implement it (delay, module) are returned unchanged.
//
// On an assertion failure the result is marked failed (AssertionResults captured,
// error surfaced) and the error is returned so the node fails — and so retry
// middleware, which wraps this call, can re-run the node. Output extraction and
// schema validation run only after all assertions pass; produced outputs are
// merged into the result.
func applyAssertionsAndOutputs(
	n node.AnyNode, res spi.AnyResult, ec spi.ExecutionContext,
) (spi.AnyResult, error) {
	provider, ok := res.(node.AssertionContextProvider)
	if !ok {
		return res, nil
	}
	rc := provider.AssertionContext()
	if rc == nil {
		// No context (e.g. an error result built before the exchange completed).
		return res, nil
	}

	failer, _ := res.(interface {
		SetAssertionResults([]spi.AssertionResult)
		Fail(error, string)
		MergeOutputs(map[string]any)
	})

	assertions, resolveErr := node.ResolveAssertions(ec, n.GetAssertions())
	if resolveErr != nil {
		if failer != nil {
			failer.Fail(resolveErr, "ASSERTION_FAILED")
		}
		return res, resolveErr
	}

	assertionResults, assertErr := node.EvaluateAssertions(assertions, rc)
	if failer != nil {
		failer.SetAssertionResults(assertionResults)
	}
	if assertErr != nil {
		assertErr = withoutWithheldValues(ec.Context(), n, res, assertionResults, assertErr)
		assertErr = withUnfollowedRedirect(ec.Context(), n, res, assertionResults, "ASSERTION_FAILED", assertErr)
		if failer != nil {
			failer.MergeOutputs(extractAvailableOutputs(n, rc))
			failer.Fail(assertErr, "ASSERTION_FAILED")
		}
		// A failed or erroring assertion is a user-caused outcome — the target
		// endpoint's response did not match the flow's assertions — already
		// reported on the result above. Return it as a UserError so the engine's
		// node-failure log classifies it at debug rather than error; a bare error
		// here surfaces expected assertion failures as error-level "Node execution
		// failed" logs that trip app-error alerts.
		return res, spi.NewUserError("ASSERTION_FAILED", assertErr.Error(), nil)
	}

	produced, extractErr := node.ExtractOutputs(n.GetOutputs(), rc)
	if extractErr != nil {
		extractErr = withUnfollowedRedirect(
			ec.Context(), n, res, assertionResults, "OUTPUT_EXTRACTION_FAILED", extractErr)
		if failer != nil {
			failer.Fail(extractErr, "OUTPUT_EXTRACTION_FAILED")
		}
		// Output extraction against the target's response is user-caused, same as
		// an assertion failure: wrap as a UserError so it logs at debug.
		return res, spi.NewUserError("OUTPUT_EXTRACTION_FAILED", extractErr.Error(), nil)
	}
	if failer != nil {
		failer.MergeOutputs(produced)
	}

	// Validate the OutputSchema against the result's full output set after the
	// merge, not just the freshly-extracted map: nodes whose outputs are produced
	// in Execute (e.g. set-variable) rather than by extractors expose them on the
	// result, and ExtractOutputs returns nothing for them. For extractor nodes
	// (request) the merged set equals the produced set, so behavior is unchanged.
	effectiveOutputs := produced
	if outputs := res.GetOutputs(); len(outputs) > 0 {
		effectiveOutputs = outputs
	}
	if validateErr := node.ValidateOutputs(n.OutputSchema(), effectiveOutputs); validateErr != nil {
		if failer != nil {
			failer.Fail(validateErr, "OUTPUT_VALIDATION_FAILED")
		}
		// A missing required output is a user-caused outcome (the flow declared an
		// output its response did not yield): wrap as a UserError so it logs at
		// debug rather than error.
		return res, spi.NewUserError("OUTPUT_VALIDATION_FAILED", validateErr.Error(), nil)
	}

	return res, nil
}

// withoutWithheldValues returns the error of a failed assertion without the values it
// compared when the node reports a secret that is masked by name only: masking by value
// would not find it in the message. The secret outputs of n are learned first.
func withoutWithheldValues(
	ctx context.Context, n node.AnyNode, res spi.AnyResult, results []spi.AssertionResult, err error,
) error {
	learnSecretOutputs(ctx, n, res)
	if !redact.Sealed(ctx, n.GetID()) {
		return err
	}
	failed := results[len(results)-1]
	return spi.NewUserError("ASSERTION_FAILED", fmt.Sprintf("assertion %d failed: %s %s; the values are left out, "+
		"because they could show a secret that is too short to mask", failed.Index+1, failed.Extractor, failed.Operator), nil)
}

// withUnfollowedRedirect adds to the error of a failed assertion or output that
// the server redirected and the step did not follow. When only something else
// than the status failed and a status assertion passed, the step expects the
// redirect, so its error stays as it is.
func withUnfollowedRedirect(
	ctx context.Context, n node.AnyNode, res spi.AnyResult, results []spi.AssertionResult, code string, err error,
) error {
	reporter, ok := res.(node.UnfollowedRedirectReporter)
	if !ok {
		return err
	}
	statusPassed, statusFailed := false, false
	for _, result := range results {
		if result.Extractor == string(spi.ExtractorTypeStatusCode) {
			statusPassed = statusPassed || result.Passed
			statusFailed = statusFailed || !result.Passed
		}
	}
	if statusPassed && !statusFailed {
		return err
	}
	hint := reporter.UnfollowedRedirect().Hint(ctx, n.GetID())
	if hint == "" {
		return err
	}
	return spi.NewUserError(code, err.Error()+hint, nil)
}

// extractAvailableOutputs keeps every output a failed node's response still
// yields, so an always-run cleanup can reference the resource it created.
func extractAvailableOutputs(n node.AnyNode, rc extractors.ResponseContext) map[string]any {
	outputs := n.GetOutputs()
	available := make(map[string]any, len(outputs))
	for _, output := range outputs {
		if output.Extractor == nil {
			continue
		}
		value, err := output.Extractor.Extract(rc)
		if err != nil {
			// This extraction is best effort after the assertion already failed;
			// report its omission at debug without another terminal failure log.
			log.Debug().
				Str("nodeID", n.GetID()).
				Str("outputName", output.Name).
				Str("error", spi.SafeErrorMessage(err)).
				Msg("Output unavailable after assertion failure")
			continue
		}
		available[output.Name] = value
	}
	return available
}

func (engine *FlowEngine) propagateNodeOutputs(
	n node.AnyNode,
	result spi.AnyResult,
	state *executionState,
) {
	outputs := result.GetOutputs()
	nodeID := n.GetID()
	nodeType := n.GetType()
	copiedOutputs := make(map[string]any, len(outputs))
	maps.Copy(copiedOutputs, outputs)

	state.allOutputs[nodeID] = copiedOutputs

	for key, value := range copiedOutputs {
		flatKey := fmt.Sprintf("%s.%s", nodeID, key)
		state.result.FinalOutputs[flatKey] = value
	}

	log.Debug().
		Str("flowName", engine.flow.Name).
		Str("nodeID", nodeID).
		Str("nodeType", string(nodeType)).
		Int("outputCount", len(outputs)).
		Msg("Node outputs stored")
}

type httpCallSetter interface {
	SetHTTPCalls(groups []spi.HTTPCallGroup)
}

// runContext returns the context the flow runs on.
func (engine *FlowEngine) runContext() context.Context {
	if engine.ctx == nil {
		return context.Background()
	}
	return engine.ctx
}

// nodeCallContext returns the context a node runs on. A top-level node gets
// its own HTTP call collector; a node of a loop, poll or module body already
// runs on its top-level node's context, so its calls join that node's result.
func nodeCallContext(ctx context.Context) (context.Context, *httpcall.Collector) {
	if httpcall.CollectorFrom(ctx) != nil {
		return ctx, nil
	}
	collector := httpcall.NewCollector()
	return httpcall.WithCollector(ctx, collector), collector
}

// buildExecutionContext assembles the per-node ExecutionContext, propagating the
// node's context, module resolver/executor, and dynamic vars.
func (engine *FlowEngine) buildExecutionContext(
	ctx context.Context,
	inputs map[string]any,
	outputView spi.OutputView,
	emptyInputs map[string]bool,
) spi.ExecutionContext {
	return spi.ExecutionContext{
		Ctx:            ctx,
		Inputs:         inputs,
		FlowInputs:     outputView.Node(""),
		EmptyInputs:    emptyInputs,
		AllOutputs:     outputView,
		ModuleResolver: engine.moduleResolver,
		ModuleExecutor: moduleExecutor{
			resolver:    engine.moduleResolver,
			callStack:   engine.moduleCallStack,
			ctx:         ctx,
			dynamicVars: engine.dynamicVars,
		},
		DynamicVars: engine.dynamicVars,
	}
}

func (engine *FlowEngine) markNodeComplete(n node.AnyNode, state *executionState) {
	successors := engine.nodeEdgeOutput[n]
	for _, successor := range successors {
		state.remainingInputs[successor]--
	}
	delete(state.remainingInputs, n)
}

func (engine *FlowEngine) markNodeFailed(n node.AnyNode, state *executionState) {
	state.failedNodes[n.GetID()] = true
	var cause failedSteps
	cause.addName(engine.nodeDisplayName(n.GetID()))
	state.failureCause[n.GetID()] = cause
}

// recordSkippedNode builds the skipped result, stores it, emits a NodeFinished
// event (so SSE/persistence observe the skip), and unblocks successors through
// markNodeComplete. All skip paths complete their scheduler dependencies.
func (engine *FlowEngine) recordSkippedNode(
	n node.AnyNode,
	state *executionState,
) {
	startedAt := time.Now()
	result := engine.createSkippedNodeResult(n, nil, state)
	state.result.ExecutionResults[n.GetID()] = result
	state.skippedNodes[n.GetID()] = true
	if engine.isRoutedAway(n, state) {
		state.routedAway[n.GetID()] = true
	}
	engine.observer.NodeFinished(NodeFinishedEvent{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    n.GetType(),
		StartedAt:   startedAt,
		FinishedAt:  time.Now(),
		DurationMs:  0,
		Result:      result,
	})
	engine.markNodeComplete(n, state)
}

func (engine *FlowEngine) finalizeExecution(state *executionState) error {
	if state.result.Error != nil {
		state.result.Success = false
		state.result.DurationMS = time.Since(state.startTime).Milliseconds()
		return state.result.Error
	}

	if len(state.remainingInputs) > 0 {
		state.result.Error = fmt.Errorf(
			"cycle detected or unreachable nodes: %d nodes not executed",
			len(state.remainingInputs),
		)
		state.result.DurationMS = time.Since(state.startTime).Milliseconds()
		log.Error().
			Str("flowName", engine.flow.Name).
			Int("unreachableNodeCount", len(state.remainingInputs)).
			Err(state.result.Error).
			Int64("durationMS", state.result.DurationMS).
			Msg("Flow execution failed: cycle or unreachable nodes detected")
		return state.result.Error
	}

	state.result.Success = true
	state.result.DurationMS = time.Since(state.startTime).Milliseconds()
	log.Info().
		Str("flowName", engine.flow.Name).
		Int("executedNodes", state.executedCount).
		Int64("durationMS", state.result.DurationMS).
		Msg("Flow execution completed successfully")
	return nil
}

// resolveBlockedAlwaysNodes handles always nodes that are stuck: every one of
// their predecessors finished (ran, failed, or was skipped), yet the abort left
// their edge count above zero, so readyNodes never offers them. A blocked node
// whose required runtime inputs all exist still RUNS — a cleanup step must not
// lose its turn just because a sibling test step failed upstream. A node missing
// an input is skipped, unless it reads an output its producer never declares:
// that one fails without executing (settleAlwaysMissingInputs). Every outcome
// unblocks later cleanup joins, such as delete_product after a delete_* step.
func (engine *FlowEngine) resolveBlockedAlwaysNodes(scheduler *phaseScheduler, state *executionState) bool {
	toRun := make([]node.AnyNode, 0)
	toSkip := make([]node.AnyNode, 0)
	for _, currentNode := range engine.flow.Nodes {
		if currentNode.GetRunWhen() != spi.RunWhenAlways {
			continue
		}
		if _, exists := state.remainingInputs[currentNode]; !exists {
			continue
		}
		if engine.hasRemainingAlwaysPredecessor(currentNode, state) {
			continue
		}
		if !engine.isRoutedAway(currentNode, state) && engine.runsOrFailsOnInputs(currentNode, state) {
			toRun = append(toRun, currentNode)
		} else {
			toSkip = append(toSkip, currentNode)
		}
	}

	if len(toRun) == 0 && len(toSkip) == 0 {
		return false
	}

	for _, currentNode := range toSkip {
		engine.recordSkippedNode(currentNode, state)
	}
	for _, currentNode := range toRun {
		scheduler.start(currentNode)
	}

	return true
}

// runsOrFailsOnInputs reports whether n has all its inputs, or reads an output
// its producer never declares. The scheduler takes n in both cases: it executes
// in the first, and fails before it executes in the second.
func (engine *FlowEngine) runsOrFailsOnInputs(n node.AnyNode, state *executionState) bool {
	if len(engine.collectMissingInputs(n, node.NewOutputView(state.allOutputs))) == 0 {
		return true
	}
	_, found := engine.undeclaredOutputRef(n, state)
	return found
}

func (engine *FlowEngine) hasRemainingAlwaysPredecessor(
	currentNode node.AnyNode,
	state *executionState,
) bool {
	for _, predecessor := range engine.nodeEdgeSource[currentNode] {
		if _, exists := state.remainingInputs[predecessor]; !exists {
			continue
		}
		if predecessor.GetRunWhen() == spi.RunWhenAlways {
			return true
		}
	}
	return false
}

// flowInputRoot returns the flow input that ref, or a dotted prefix of it,
// names: the input owns the reference whether or not its fields resolve.
func flowInputRoot(ref string, allOutputs spi.OutputView) (string, bool) {
	for candidate := ref; ; {
		if _, exists := allOutputs.Get("", candidate); exists {
			return candidate, true
		}
		end := strings.LastIndex(candidate, ".")
		if end <= 0 {
			return "", false
		}
		candidate = candidate[:end]
	}
}
