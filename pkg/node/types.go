package node

import (
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// AnyNode is the full authoring/engine view of a node: the capability-agnostic
// core (spi.Node) plus the assertion and output accessors, which carry concrete
// extractor decode/eval behavior and therefore stay in this package.
type AnyNode interface {
	spi.Node

	// GetAssertions returns the list of assertions to validate during execution.
	// Assertions should be evaluated before extractions.
	GetAssertions() []CompositeAssertion

	// GetOutputs returns the list of extractions to perform on the response/data.
	// Outputs should be evaluated after assertions pass.
	GetOutputs() []Output
}

// RequestExecutionResult stores HTTP request node execution data.
type RequestExecutionResult struct {
	spi.BaseExecutionResult

	// HTTP Request fields
	RequestMethod  string            `json:"request_method"`
	RequestURL     string            `json:"request_url"`
	RequestHeaders map[string]string `json:"request_headers"`
	RequestBody    any               `json:"request_body,omitempty"`

	// HTTP Response fields
	ResponseStatusCode int                 `json:"response_status_code"`
	ResponseHeaders    map[string][]string `json:"response_headers"`
	ResponseBody       []byte              `json:"response_body,omitempty"`
	ResponseBodyParsed any                 `json:"response_body_parsed,omitempty"`
	// ResponseBodyTruncated reports a body cut to ReportedResponseBodyBytes and
	// sent without its parsed form.
	ResponseBodyTruncated bool `json:"response_body_truncated,omitempty"`

	// AssertionResults now lives on the embedded BaseExecutionResult so the
	// engine-level assertion pass fills it uniformly; the wire shape (the
	// "assertion_results" tag) is unchanged.

	// assertionCtx is the ResponseContext the engine's assertion/output pass
	// evaluates against. It is built during Execute (on a successful HTTP
	// exchange) and exposed via AssertionContext(); it is never serialized.
	assertionCtx extractors.ResponseContext
	// bodyHold is the response budget reservation for the body assertionCtx holds.
	bodyHold *bodyReservation

	// Timing
	DurationMs int64 `json:"duration_ms"`
}

// AssertionContext exposes the ResponseContext the engine-level assertion/output
// pass evaluates against. It satisfies AssertionContextProvider; a nil context
// (e.g. an error result built before the HTTP exchange completed, or one whose
// response was released) signals the engine to skip the pass.
func (r *RequestExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// ReleaseResponse drops the response the assertion/output pass evaluated and
// returns its bytes to the response budget. The result keeps the body it
// reports; the full body of a large response becomes garbage. It satisfies
// ResponseReleaser and is safe to call more than once.
func (r *RequestExecutionResult) ReleaseResponse() {
	r.assertionCtx = nil
	r.bodyHold.release()
}

// DelayExecutionResult stores delay node execution data.
type DelayExecutionResult struct {
	spi.BaseExecutionResult

	DelayMs    int64     `json:"delay_ms"`
	DelayUntil time.Time `json:"delay_until"`
}

// ModuleExecutionResult stores nested module execution data.
type ModuleExecutionResult struct {
	spi.BaseExecutionResult

	FlowID            string         `json:"flow_id"`
	ChildFinalOutputs map[string]any `json:"child_final_outputs,omitempty"`
	DurationMs        int64          `json:"duration_ms"`
}

// SetVariableExecutionResult stores set-variable node execution data. The
// computed named values are exposed both as the node Outputs (via the embedded
// base) and as the engine sees them; DurationMs records resolution time.
type SetVariableExecutionResult struct {
	spi.BaseExecutionResult

	DurationMs int64 `json:"duration_ms"`
}

// InputExecutionResult stores input node execution data.
type InputExecutionResult struct {
	spi.BaseExecutionResult

	DurationMs int64 `json:"duration_ms"`
}

// AssertionContext exposes the resolved input parameters map for assertions.
func (r *InputExecutionResult) AssertionContext() extractors.ResponseContext {
	if r.Outputs == nil {
		return nil
	}
	return extractors.NewValueResponseContext(r.Outputs)
}

// OutputExecutionResult stores output node execution data.
type OutputExecutionResult struct {
	spi.BaseExecutionResult

	DurationMs int64 `json:"duration_ms"`
}

// AssertionContext exposes the resolved output fields map for assertions.
func (r *OutputExecutionResult) AssertionContext() extractors.ResponseContext {
	if r.Outputs == nil {
		return nil
	}
	return extractors.NewValueResponseContext(r.Outputs)
}

// AssertionContext exposes the computed variables map (the node Outputs) as the
// ResponseContext the engine-level assertion/output pass evaluates against. This
// gives set-variable nodes free assertions over their resolved variables,
// satisfying AssertionContextProvider. A nil Outputs map (e.g. an error result)
// signals the engine to skip the pass.
func (r *SetVariableExecutionResult) AssertionContext() extractors.ResponseContext {
	if r.Outputs == nil {
		return nil
	}
	return extractors.NewValueResponseContext(r.Outputs)
}

// LoopExecutionResult stores foreach loop node execution data.
type LoopExecutionResult struct {
	spi.BaseExecutionResult

	// Iterations is the number of body executions that were attempted
	// (after applying any max_iterations cap).
	Iterations int   `json:"iterations"`
	DurationMs int64 `json:"duration_ms"`

	// assertionCtx is the ResponseContext the engine's assertion/output pass
	// evaluates against. It wraps the loop's aggregate outputs ({results, count})
	// so users can assert on the collected iteration results; it is never
	// serialized. It is built during Execute on the success path only.
	assertionCtx extractors.ResponseContext
}

// AssertionContext exposes the ResponseContext the engine-level assertion/output
// pass evaluates against — the loop's aggregate outputs ({results, count}). It
// satisfies AssertionContextProvider; a nil context (e.g. an error result built
// before the loop completed) signals the engine to skip the pass.
func (r *LoopExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// PollExecutionResult stores poll-until node execution data. The poll node
// re-runs an inline body sub-flow on an interval until all of its exit-condition
// assertions pass on a single attempt, or it exhausts its attempt/deadline budget.
type PollExecutionResult struct {
	spi.BaseExecutionResult

	// Attempts is the number of body executions performed (the attempt on which
	// the poll succeeded, or the total attempts made before giving up).
	//
	// The exit-condition evaluation from the final attempt (the passing attempt on
	// success, or the last attempt on failure) is recorded in the promoted
	// BaseExecutionResult.AssertionResults field.
	Attempts   int   `json:"attempts"`
	DurationMs int64 `json:"duration_ms"`
}

// AssertExecutionResult stores assert node execution data: the value asserted
// over and the full set of assertion outcomes captured during evaluation.
type AssertExecutionResult struct {
	spi.BaseExecutionResult

	// AssertionResults now lives on the embedded BaseExecutionResult so the
	// engine-level assertion pass fills it uniformly (wire tag "assertion_results"
	// unchanged).
	//
	// assertionCtx is the ResponseContext the engine's assertion/output pass
	// evaluates against. It is built during Execute from the resolved target
	// value and exposed via AssertionContext(); it is never serialized.
	assertionCtx extractors.ResponseContext

	DurationMs int64 `json:"duration_ms"`
}

// AssertionContext exposes the ResponseContext the engine-level assertion/output
// pass evaluates against. It satisfies AssertionContextProvider; a nil context
// (e.g. an error result built before the target was resolved) signals the
// engine to skip the pass.
func (r *AssertExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// BranchExecutionResult stores value-based routing decision data. It implements
// spi.RoutingResult so the engine skips the successor subtrees the branch routed
// away from.
type BranchExecutionResult struct {
	spi.BaseExecutionResult

	// MatchedTarget is the successor node ID execution was routed to, or "" when
	// no case matched and no default was configured.
	MatchedTarget string `json:"matched_target"`
	// RoutedTargetIDs holds the chosen successor node IDs (one element when a
	// case/default matched, empty otherwise).
	RoutedTargetIDs []string `json:"routed_targets"`
	// UnevaluatedCases lists the cases whose condition could not be evaluated
	// and so did not match. A typo in a path shows up here instead of quietly
	// sending every run to the default.
	UnevaluatedCases []UnevaluatedBranchCase `json:"unevaluated_cases,omitempty"`
	DurationMs       int64                   `json:"duration_ms"`
}

// UnevaluatedBranchCase is a branch case whose condition could not be evaluated.
type UnevaluatedBranchCase struct {
	// Index is the 0-based position of the case, as in the matchedIndex output.
	Index int `json:"index"`
	// Reason names the condition, never the value it read.
	Reason string `json:"reason"`
}

// RoutedTargets implements spi.RoutingResult, returning the successor node IDs
// this branch routed execution to.
func (r *BranchExecutionResult) RoutedTargets() []string {
	return r.RoutedTargetIDs
}

// SseExecutionResult stores SSE (Server-Sent Events) node execution data.
type SseExecutionResult struct {
	spi.BaseExecutionResult

	// RequestMethod and RequestURL capture the resolved connection details.
	RequestMethod string `json:"request_method"`
	RequestURL    string `json:"request_url"`

	// Events holds every dispatched event's parsed data (JSON when the data was
	// valid JSON, otherwise the raw string), in arrival order.
	Events []any `json:"events"`
	// EventCount is len(Events).
	EventCount int `json:"event_count"`

	// AssertionResults (every assertion evaluated across all events, pass or
	// fail, with Index repurposed to carry the event index) is inherited from the
	// embedded BaseExecutionResult so the wire shape stays uniform across nodes.

	// StopReason records why streaming stopped (max_events, completion_event,
	// timeout, eof, assertion_failure).
	StopReason string `json:"stop_reason,omitempty"`

	// Timing
	DurationMs int64 `json:"duration_ms"`
}

// WebhookWaitExecutionResult stores webhook-wait node execution data. The node
// polls the webhook requests captured for this execution until a stored request passes its assertions.
type WebhookWaitExecutionResult struct {
	spi.BaseExecutionResult

	DurationMs int64 `json:"duration_ms"`
	// RecentRequests holds the newest requests a failed wait saw, at most five.
	RecentRequests []map[string]any `json:"recent_requests,omitempty"`
	// Expectations is the verdict per expected event, in declaration order.
	Expectations []ExpectationOutcome `json:"expectations,omitempty"`
}
