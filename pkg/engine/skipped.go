package engine

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func (engine *FlowEngine) createSkippedNodeResult(
	n node.AnyNode,
	validationErr error,
	state *executionState,
) spi.AnyResult {
	skipReason, errorMessage, missingInputs := engine.describeSkipCause(n, state)
	if validationErr != nil && validationErr.Error() != "" && skipReason == skipReasonNotReachable {
		// Preserve a validator-supplied message when we have nothing better.
		errorMessage = validationErr.Error()
	}
	errorCode := "NODE_SKIPPED"

	base := spi.BaseExecutionResult{
		NodeID:        n.GetID(),
		DisplayName:   n.GetDisplayName(),
		NodeType:      n.GetType(),
		RunWhen:       n.GetRunWhen(),
		Inputs:        map[string]any{},
		Outputs:       map[string]any{},
		ErrorCode:     &errorCode,
		ErrorMsg:      &errorMessage,
		SkipReason:    &skipReason,
		MissingInputs: missingInputs,
		ExecutedAt:    time.Now(),
	}

	return newKindResult(base)
}

// newKindResult wraps base in the result type of its node kind, for a node
// that ended without running: skipped, or failed on a missing input.
func newKindResult(base spi.BaseExecutionResult) spi.AnyResult {
	result, ok := node.NewSkippedResult(base.NodeType, base)
	if !ok {
		panic(fmt.Sprintf("unsupported node type: %s", base.NodeType))
	}
	return result
}

const (
	skipReasonDependencyFailed  = "dependency_failed"
	skipReasonDependencySkipped = "dependency_skipped"
	skipReasonMissingInputs     = "missing_inputs"
	skipReasonNotReachable      = "not_reachable_after_main_phase"
	skipReasonRoutedAway        = "routed_away_by_branch"
)

// describeSkipCause classifies why a node was skipped and produces a
// human-readable message that names the responsible upstream step. Returns the
// machine-readable reason code, the message, and the sorted missing input refs.
func (engine *FlowEngine) describeSkipCause(
	n node.AnyNode,
	state *executionState,
) (string, string, []string) {
	outputView := node.NewOutputView(state.allOutputs)
	missingInputs := engine.collectMissingInputs(n, outputView)
	sort.Strings(missingInputs)

	// A node skipped purely because a branch routed every incoming edge away
	// (with no failed/skipped dependency to blame and no missing runtime inputs)
	// is an intentional routing outcome, not an error — name the branch.
	if routedBy, ok := engine.routedAwayBy(n, state); ok {
		if engine.isFailureEdge(routedBy.id, n.GetID()) {
			return skipReasonRoutedAway,
				fmt.Sprintf("Skipped because step %q did not fail; this step runs only on its failure", routedBy.name),
				missingInputs
		}
		return skipReasonRoutedAway,
			fmt.Sprintf("Skipped because branch %q routed execution down a different path", routedBy.name),
			missingInputs
	}

	cause := engine.inputSkipCause(n, missingInputs, outputView, state)
	switch {
	case len(cause.failed.names) > 0:
		return skipReasonDependencyFailed,
			"Skipped because " + failedStepsPhrase(cause.failed),
			missingInputs
	case cause.skipped != "" && len(cause.skippedAfter.names) > 0:
		// An always node runs because of a failure, so "because step X
		// failed" would contradict it: name the skipped step it reads.
		return skipReasonDependencySkipped,
			fmt.Sprintf("Skipped because it reads step %q, which was skipped because %s",
				cause.skipped, failedStepsPhrase(cause.skippedAfter)),
			missingInputs
	case cause.skipped != "":
		return skipReasonDependencySkipped,
			fmt.Sprintf("Skipped because step %q was skipped", cause.skipped),
			missingInputs
	case len(missingInputs) > 0:
		return skipReasonMissingInputs,
			fmt.Sprintf("Skipped because required inputs were unavailable: %v", missingInputs),
			missingInputs
	case len(state.failureCause[n.GetID()].names) > 0:
		return skipReasonDependencyFailed,
			"Skipped because " + failedStepsPhrase(state.failureCause[n.GetID()]),
			missingInputs
	default:
		return skipReasonNotReachable,
			"Skipped because the node could not be reached after the main phase finished",
			missingInputs
	}
}

// undeclaredOutputRef returns the first missing input of n, in name order, that
// reads an output its producer does not declare although it passed. No response
// can fill such a reference, so it is always a mistake in the flow. A declared
// output that is empty this time, such as the first item of an empty list, is not
// one, and neither is a miss that a failed or skipped step explains.
func (engine *FlowEngine) undeclaredOutputRef(n node.AnyNode, state *executionState) (string, bool) {
	reason, _, missingInputs := engine.describeSkipCause(n, state)
	if reason != skipReasonMissingInputs {
		return "", false
	}
	outputView := node.NewOutputView(state.allOutputs)
	for _, ref := range missingInputs {
		sourceNodeID, outputKey, err := resolveDataRef(ref, outputView)
		if err != nil || sourceNodeID == "" || !outputView.HasNode(sourceNodeID) {
			continue
		}
		producer, known := engine.nodeMap[sourceNodeID]
		if known && !flow.MayGiveOutput(producer, outputKey) {
			return ref, true
		}
	}
	return "", false
}

// inputSkipCause names the steps behind n's missing inputs.
type inputSkipCause struct {
	// failed lists the failed steps n's inputs come from, directly or through
	// a step that was skipped because of them.
	failed failedSteps
	// skipped is the first skipped step an always node reads, and
	// skippedAfter the failed steps that skipped it, if any.
	skipped      string
	skippedAfter failedSteps
}

// inputSkipCause classifies the producers of n's missing inputs. For an
// on_success node, a producer skipped because of a failure counts as that
// failure: the node would be skipped after it anyway. An always node runs
// after failures, so for it such a producer is a skipped step.
func (engine *FlowEngine) inputSkipCause(
	n node.AnyNode,
	missingInputs []string,
	outputView spi.OutputView,
	state *executionState,
) inputSkipCause {
	var cause inputSkipCause
	seen := make(map[string]bool)
	for _, inputRef := range missingInputs {
		// resolveDataRef keeps a path rooted at a flow input with that input,
		// so a missing field is not blamed on a skipped step of the same name.
		sourceNodeID, _, err := resolveDataRef(inputRef, outputView)
		if err != nil || sourceNodeID == "" || seen[sourceNodeID] {
			continue
		}
		seen[sourceNodeID] = true
		failedBy := state.failureCause[sourceNodeID]
		switch {
		case state.failedNodes[sourceNodeID] ||
			(len(failedBy.names) > 0 && n.GetRunWhen() != spi.RunWhenAlways):
			cause.failed.add(failedBy)
		case state.skippedNodes[sourceNodeID] && cause.skipped == "":
			cause.skipped = engine.nodeDisplayName(sourceNodeID)
			cause.skippedAfter = failedBy
		}
	}
	return cause
}

// failedStepsPhrase reads `step "a" failed`, `steps "a" and "b" failed`, or
// `steps "a", "b", "c" and others failed` when more failed than it names.
func failedStepsPhrase(steps failedSteps) string {
	quoted := make([]string, len(steps.names))
	for i, name := range steps.names {
		quoted[i] = fmt.Sprintf("%q", name)
	}
	switch {
	case steps.more:
		return "steps " + strings.Join(quoted, ", ") + " and others failed"
	case len(quoted) == 1:
		return "step " + quoted[0] + " failed"
	default:
		last := len(quoted) - 1
		return "steps " + strings.Join(quoted[:last], ", ") + " and " + quoted[last] + " failed"
	}
}

// routingSource names the predecessor whose dead edge explains a routed-away
// skip: a branch, or the source of a failure edge that did not fail.
type routingSource struct {
	id   string
	name string
}

// routedAwayBy reports the predecessor whose dead edge (a branch routed away
// from it, or a failure edge whose source did not fail) left n with no live
// incoming edge, when that is the reason n was skipped. It returns false when
// n has a failed or skipped predecessor (those are reported with a more
// specific reason) or when no predecessor edge is dead.
func (engine *FlowEngine) routedAwayBy(n node.AnyNode, state *executionState) (routingSource, bool) {
	predecessors := engine.nodeEdgeSource[n]
	if len(predecessors) == 0 {
		return routingSource{}, false
	}

	var routedBy routingSource
	for _, predecessor := range predecessors {
		predID := predecessor.GetID()
		switch {
		case state.failedNodes[predID]:
			// A failed dependency is a more specific, higher-priority reason.
			return routingSource{}, false
		case engine.edgeDead(predecessor, n, state):
			if routedBy.id == "" {
				routedBy = routingSource{id: predID, name: engine.nodeDisplayName(predID)}
			}
		case state.skippedNodes[predID]:
			// Skipped dependency: keep looking; a sibling dead edge may still
			// explain this skip, but a skipped dep alone is reported elsewhere.
		default:
			// A live predecessor that neither failed, was skipped, nor routed
			// away means this node was not eliminated by routing.
			return routingSource{}, false
		}
	}
	if routedBy.id == "" {
		return routingSource{}, false
	}
	return routedBy, true
}

func (engine *FlowEngine) nodeDisplayName(nodeID string) string {
	if n, ok := engine.nodeMap[nodeID]; ok {
		if name := n.GetDisplayName(); name != "" {
			return name
		}
	}
	return nodeID
}

func (engine *FlowEngine) collectMissingInputs(n node.AnyNode, outputView spi.OutputView) []string {
	missing := []string{}
	for _, inputKey := range n.InputSchema() {
		sourceNodeID, outputKey, err := resolveDataRef(inputKey, outputView)
		if err != nil {
			missing = append(missing, inputKey)
			continue
		}
		if !outputView.HasNode(sourceNodeID) {
			missing = append(missing, inputKey)
			continue
		}
		if _, exists := lookupOutput(outputView, sourceNodeID, outputKey); !exists {
			missing = append(missing, inputKey)
		}
	}
	return missing
}
