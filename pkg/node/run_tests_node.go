package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	runTestsURLInputKey = "run_tests.url"

	defaultRunTestsTimeoutMs = 10 * 60 * 1000
	minRunTestsTimeoutMs     = 1000
	maxRunTestsTimeoutMs     = 60 * 60 * 1000

	// The wait between two reads starts at firstTestsPoll and doubles to
	// maxTestsPoll while no test ends. A test that ended freed a place for the next
	// one, which only a read starts, so the wait then starts over.
	firstTestsPoll  = time.Second
	maxTestsPoll    = 3 * time.Second
	testsPollGrowth = 2

	// stopTestsTimeout bounds the call that stops the tests, retries included. The
	// end of a cancelled run waits for it.
	stopTestsTimeout = 15 * time.Second
	// A run with a time limit keeps stopTestsTimeout of it for the stop and the steps
	// after a failure, but at most one part in stopTestsShare of what is left.
	stopTestsShare = 10
	// shownTimeout rounds the time that a message names.
	shownTimeout = 100 * time.Millisecond

	// A failure names this many tests, each name cut to this many characters.
	maxNamedTests  = 3
	maxQuotedRunes = 80
)

// Error codes of the run_tests node. A refusal of Echopoint keeps its own code.
const (
	testsFailedCode         = "TESTS_FAILED"
	testsTimeoutCode        = "TESTS_TIMEOUT"
	testsStoppedCode        = "RUN_TESTS_STOPPED"
	runTestsUnavailableCode = "RUN_TESTS_UNAVAILABLE"

	// testsNotStartedCode is Echopoint's answer to a stop of tests it does not know.
	testsNotStartedCode = "TESTS_NOT_STARTED"
)

// ErrRunOver is the error of a TestBatches call that Echopoint refused because the
// run has ended, for example because a member stopped it.
var ErrRunOver = errors.New("the run was ended by Echopoint")

// Statuses of a batch of tests and of one test.
const (
	testsQueued    = "queued"
	testsStarting  = "starting"
	testsWaiting   = "waiting"
	testsRunning   = "running"
	testsPassed    = "passed"
	testsFailed    = "failed"
	testsCancelled = "cancelled"
)

// RunTestsData is the part of a run_tests node that the runner applies. Echopoint
// reads the rest, such as the tags, from its own copy of the flow: a runner
// cannot ask for other tests than the flow names.
type RunTestsData struct {
	TimeoutMs int `json:"timeout_ms,omitempty"`
}

// RunTestsNode asks Echopoint to run test flows and waits for their verdict.
// Echopoint chooses, starts, counts and stops the tests, each a run of its own.
type RunTestsNode struct {
	BaseNode

	Data RunTestsData `json:"data"`
}

// TestBatch is the state of the tests of one run_tests node.
type TestBatch struct {
	Status string    `json:"status"`
	Total  int       `json:"total"`
	Passed int       `json:"passed"`
	Failed int       `json:"failed"`
	Tests  []TestRun `json:"tests"`
}

// TestRun is one test of a TestBatch.
type TestRun struct {
	FlowID       string `json:"flow_id"`
	FlowName     string `json:"flow_name"`
	WorkspaceID  string `json:"workspace_id"`
	ExecutionID  string `json:"execution_id,omitempty"`
	Status       string `json:"status"`
	StartedAt    string `json:"started_at,omitempty"`
	DurationMs   *int64 `json:"duration_ms,omitempty"`
	ErrorMessage string `json:"error_message,omitempty"`
}

// TestBatches calls Echopoint for the run_tests nodes of a run. Each method
// repeats its call over a passing fault until ctx ends, and returns a refusal of
// Echopoint as a spi.UserError with Echopoint's code. Before a method returns
// ErrRunOver it cancels the context of the run, so that no other step starts.
type TestBatches interface {
	// StartTests starts the tests at address, or finds those that an earlier call
	// started.
	StartTests(ctx context.Context, address string) (TestBatch, error)
	// ReadTests reads the tests and lets Echopoint start the next ones.
	ReadTests(ctx context.Context, address string) (TestBatch, error)
	// StopTests cancels the tests that have not ended.
	StopTests(ctx context.Context, address string) (TestBatch, error)
}

type testBatchesKey struct{}

// WithTestBatches returns ctx giving the run_tests nodes run on it a way to call
// Echopoint. Without it, or with nil, they fail with RUN_TESTS_UNAVAILABLE.
func WithTestBatches(ctx context.Context, batches TestBatches) context.Context {
	return context.WithValue(ctx, testBatchesKey{}, batches)
}

// RunTestsExecutionResult is the result of a run_tests node. Its outputs hold the
// counts and the tests, also when the node failed.
type RunTestsExecutionResult struct {
	spi.BaseExecutionResult

	DurationMs int64 `json:"duration_ms"`

	assertionCtx extractors.ResponseContext
}

// AssertionContext lets assertions and declared outputs read the outputs as a body.
func (r *RunTestsExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// InputSchema is empty: no field of the node is a template.
func (n *RunTestsNode) InputSchema() []string {
	return []string{}
}

// OutputSchema lists what the node always publishes, and the outputs it declares.
func (n *RunTestsNode) OutputSchema() []string {
	schema := []string{"total", "passed", "failed", "tests"}
	for _, output := range n.GetOutputs() {
		schema = append(schema, output.Name)
	}
	return schema
}

// Validate refuses a timeout outside the range that Echopoint accepts.
func (n *RunTestsNode) Validate() error {
	timeout := n.Data.TimeoutMs
	if timeout != 0 && (timeout < minRunTestsTimeoutMs || timeout > maxRunTestsTimeoutMs) {
		return fmt.Errorf("run_tests node %s: timeout_ms must be between %d and %d",
			n.GetID(), minRunTestsTimeoutMs, maxRunTestsTimeoutMs)
	}
	return nil
}

// Execute starts the tests, waits for them and reports their verdict.
func (n *RunTestsNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	started := time.Now()
	batch, err := n.run(ctx)
	return n.result(ctx.Inputs, batch, err, started), err
}

func (n *RunTestsNode) run(ctx spi.ExecutionContext) (TestBatch, error) {
	batches, _ := ctx.Context().Value(testBatchesKey{}).(TestBatches)
	base := lookupFlowInput(ctx, runTestsURLInputKey)
	_, hasToken := spi.JobTokenFromContext(ctx.Context())
	if batches == nil || base == "" || !hasToken {
		return TestBatch{}, spi.NewUserError(
			runTestsUnavailableCode,
			"this run cannot run tests: the step works only in a run that Echopoint started, at the top level of its flow",
			nil,
		)
	}
	return n.runTests(ctx.Context(), stepTests{
		batches: batches, address: strings.TrimRight(base, "/") + "/" + url.PathEscape(n.GetID()), nodeID: n.GetID(),
	})
}

func (n *RunTestsNode) runTests(ctx context.Context, tests stepTests) (TestBatch, error) {
	if ctx.Err() != nil {
		return TestBatch{}, ctx.Err() // Nothing started, and a stop would use up the time of the cleanup steps.
	}
	timeout, cut := n.timeout(ctx)
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	batch, err := tests.batches.StartTests(waitCtx, tests.address)
	if _, refused := spi.AsUserError(err); refused {
		return batch, err // No test started.
	}
	confirmed := err == nil
	if confirmed {
		batch, err = tests.wait(waitCtx, batch)
	}
	if err == nil {
		err = testsVerdict(batch)
		if _, failed := spi.AsUserError(err); failed || err == nil {
			return batch, err
		}
	}
	if errors.Is(err, ErrRunOver) {
		return batch, endOfRun(ctx, err)
	}

	// Whatever ended the wait, tests can be running: also when no answer said so. A
	// start without an answer can even store them after the stop.
	runEnded, timedOut := ctx.Err(), waitCtx.Err() != nil
	last := batch
	batch, stopErr := tests.stop(ctx, last, timedOut && !confirmed)
	switch {
	case errors.Is(stopErr, ErrRunOver):
		return batch, endOfRun(ctx, stopErr)
	case runEnded != nil:
		return batch, runEnded
	case !timedOut:
		return batch, err
	case stopErr == nil && (batch.Status == testsPassed || batch.Status == testsFailed):
		return batch, testsVerdict(batch) // The last test ended between the last read and the stop.
	default:
		return batch, timeoutError(last, timeout, cut, stopErr)
	}
}

// endOfRun waits until ctx, the context of the run, ends, which ErrRunOver
// announces. The cleanup steps of a flow learn of it a moment later than the others.
func endOfRun(ctx context.Context, err error) error {
	timer := time.NewTimer(stopTestsTimeout)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return err
	}
}

// timeout is how long the node waits for the tests, and whether that is shorter than
// timeout_ms because the run on ctx reaches its time limit before.
func (n *RunTestsNode) timeout(ctx context.Context) (time.Duration, bool) {
	timeout := defaultRunTestsTimeoutMs * time.Millisecond
	if n.Data.TimeoutMs > 0 {
		timeout = time.Duration(n.Data.TimeoutMs) * time.Millisecond
	}
	deadline, limited := ctx.Deadline()
	if !limited {
		return timeout, false
	}
	left := time.Until(deadline)
	left -= min(stopTestsTimeout, left/stopTestsShare)
	return min(timeout, left), left < timeout
}

// timeoutError counts the tests that had not ended in last, the state before the stop.
func timeoutError(last TestBatch, timeout time.Duration, cut bool, stopErr error) error {
	waited := timeout.Round(shownTimeout).String()
	if cut {
		waited += " (the time that the run had left)"
	}
	message := fmt.Sprintf("Echopoint did not confirm within %s that it started the tests", waited)
	stopped := ""
	if last.Total > 0 {
		message = fmt.Sprintf("%d of %d tests had not ended after %s", last.unended(), last.Total, waited)
		stopped = " and were stopped"
	}
	if stopErr != nil {
		stopped = "; Echopoint did not confirm that it stopped them"
	}
	return spi.NewUserError(testsTimeoutCode, message+stopped, nil)
}

func (n *RunTestsNode) result(
	inputs map[string]any, batch TestBatch, err error, started time.Time,
) *RunTestsExecutionResult {
	outputs := batch.outputs()
	result := &RunTestsExecutionResult{
		DurationMs: time.Since(started).Milliseconds(), assertionCtx: extractors.NewValueResponseContext(outputs),
	}
	if err != nil {
		result.BaseExecutionResult = failedNodeBase(n.BaseNode, inputs, err, runTestsFailure(err))
		result.Outputs = outputs
		return result
	}
	result.BaseExecutionResult = spi.BaseExecutionResult{
		NodeID: n.GetID(), DisplayName: n.GetDisplayName(), NodeType: spi.KindRunTests,
		Inputs: inputs, Outputs: outputs, ExecutedAt: time.Now(),
	}
	return result
}

func runTestsFailure(err error) failureDetails {
	details := failureDetails{
		Kind: spi.KindRunTests, Code: runTestsUnavailableCode,
		Message: "Echopoint did not answer about the tests as expected: " + err.Error(),
	}
	if userErr, ok := spi.AsUserError(err); ok {
		details.Code, details.Message = userErr.Code, userErr.Message
	} else if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		details.Code, details.Message = testsStoppedCode, "the run stopped before its tests ended"
	}
	return details
}

// stepTests are the tests of one run_tests node.
type stepTests struct {
	batches TestBatches
	address string
	nodeID  string
}

// wait reads the tests while they run. With an error it returns the last state
// that it read.
func (t stepTests) wait(ctx context.Context, batch TestBatch) (TestBatch, error) {
	interval := firstTestsPoll
	for batch.Status == testsRunning {
		if err := sleepCtx(ctx, interval); err != nil {
			return batch, err
		}
		next, err := t.batches.ReadTests(ctx, t.address)
		if err != nil {
			return batch, err
		}
		if next.Passed+next.Failed == batch.Passed+batch.Failed {
			interval = min(interval*testsPollGrowth, maxTestsPoll)
		} else {
			interval = firstTestsPoll
		}
		batch = next
	}
	return batch, nil
}

// stop cancels the tests, also when the run itself was cancelled. Without an
// answer it returns last. Echopoint also stops them when the run ends. With
// lateStart the start may still be in progress there, so stop asks again while
// Echopoint knows no tests.
func (t stepTests) stop(ctx context.Context, last TestBatch, lateStart bool) (TestBatch, error) {
	stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopTestsTimeout)
	defer cancel()
	stopped, err := t.batches.StopTests(stopCtx, t.address)
	for interval := firstTestsPoll; lateStart && spi.ErrorCode(err) == testsNotStartedCode; {
		if sleepCtx(stopCtx, interval) != nil {
			break
		}
		stopped, err = t.batches.StopTests(stopCtx, t.address)
		interval = min(interval*testsPollGrowth, maxTestsPoll)
	}
	if err != nil {
		log.Warn().Str("nodeID", t.nodeID).Str("error", spi.SafeErrorMessage(err)).
			Msg("could not stop the tests of a run_tests node")
		return last, err
	}
	return stopped, nil
}

// testsVerdict is nil when every test passed, and a spi.UserError when the tests
// ended otherwise. Any other error is an answer that this runner does not
// understand: an unknown status, or a pass that the counts deny.
func testsVerdict(batch TestBatch) error {
	switch batch.Status {
	case testsPassed:
		if batch.Total > 0 && batch.Passed == batch.Total && batch.Failed == 0 {
			return nil
		}
		return fmt.Errorf("the tests have the status %q with %d passed and %d failed of %d",
			testsPassed, batch.Passed, batch.Failed, batch.Total)
	case testsFailed, testsCancelled:
	default:
		return fmt.Errorf("the tests have the status %s, which this runner does not know", quoted(batch.Status))
	}
	if batch.Failed == 0 {
		return spi.NewUserError(testsFailedCode,
			fmt.Sprintf("the tests were stopped: %d of %d had passed", batch.Passed, batch.Total), nil)
	}
	var names []string
	for _, test := range batch.Tests {
		if (test.Status == testsFailed || test.Status == testsCancelled) && len(names) < maxNamedTests {
			names = append(names, quoted(test.FlowName))
		}
	}
	message := fmt.Sprintf("%d of %d tests did not pass", batch.Failed, batch.Total)
	if len(names) > 0 {
		message += ": " + strings.Join(names, ", ")
	}
	if more := batch.Failed - len(names); more > 0 && len(names) > 0 {
		message += fmt.Sprintf(" and %d more", more)
	}
	if left := batch.Total - batch.Passed - batch.Failed; left > 0 {
		message += fmt.Sprintf("; %d did not finish", left)
	}
	return spi.NewUserError(testsFailedCode, message, nil)
}

// quoted is a text of someone else for a message: in quotes and cut.
func quoted(name string) string {
	if runes := []rune(name); len(runes) > maxQuotedRunes {
		name = string(runes[:maxQuotedRunes]) + "…"
	}
	return strconv.Quote(name)
}

// unended counts the tests that had still to end: not those that Echopoint decided
// not to start.
func (b TestBatch) unended() int {
	count := 0
	for _, test := range b.Tests {
		switch test.Status {
		case testsQueued, testsStarting, testsWaiting, testsRunning:
			count++
		}
	}
	return count
}

// outputs are plain maps and lists, as template references and assertions need.
func (b TestBatch) outputs() map[string]any {
	tests := []any{}
	if raw, err := json.Marshal(b.Tests); err == nil && len(b.Tests) > 0 {
		_ = json.Unmarshal(raw, &tests)
	}
	return map[string]any{"total": b.Total, "passed": b.Passed, "failed": b.Failed, "tests": tests}
}
