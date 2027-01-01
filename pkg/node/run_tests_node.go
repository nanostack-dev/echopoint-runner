// PROTOTYPE (branch prototype/run-tests-step): a step that runs other test flows
// and waits for their verdict. Not for main.

package node

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	runTestsURLInputKey       = "run_tests.url"
	defaultRunTestsTimeoutMs  = 10 * 60 * 1000
	runTestsPollInterval      = time.Second
	runTestsRequestTimeout    = 10 * time.Second
	runTestsCancelTimeout     = 10 * time.Second
	runTestsStatusRunning     = "running"
	runTestsStatusPassed      = "passed"
	runTestsFailedCode        = "TESTS_FAILED"
	runTestsTimeoutCode       = "TESTS_TIMEOUT"
	runTestsUnavailableCode   = "RUN_TESTS_UNAVAILABLE"
	runTestsNamesInFailureMsg = 3
)

// RunTestsData is only what the wait needs. Echopoint reads the tags, the flows
// and the limits from the run's own snapshot, so a runner cannot ask for more
// than the flow says.
type RunTestsData struct {
	Tags      []string `json:"tags,omitempty"`
	FlowIDs   []string `json:"flow_ids,omitempty"`
	TimeoutMs int      `json:"timeout_ms,omitempty"`
}

// RunTestsNode asks Echopoint to run test flows and waits for their verdict.
type RunTestsNode struct {
	BaseNode

	Data RunTestsData `json:"data"`
}

// TestRun is one test of the step: a run of its own.
type TestRun struct {
	FlowID       string  `json:"flow_id"`
	FlowName     string  `json:"flow_name"`
	WorkspaceID  string  `json:"workspace_id,omitempty"`
	ExecutionID  *string `json:"execution_id,omitempty"`
	Status       string  `json:"status"`
	DurationMs   *int64  `json:"duration_ms,omitempty"`
	ErrorMessage *string `json:"error_message,omitempty"`
}

type testBatch struct {
	Status string    `json:"status"`
	Total  int       `json:"total"`
	Passed int       `json:"passed"`
	Failed int       `json:"failed"`
	Tests  []TestRun `json:"tests"`
}

// RunTestsExecutionResult is the verdict and each test.
type RunTestsExecutionResult struct {
	spi.BaseExecutionResult

	Tests      []TestRun `json:"tests"`
	DurationMs int64     `json:"duration_ms"`

	assertionCtx extractors.ResponseContext
}

// AssertionContext lets assertions read the outputs as a body.
func (r *RunTestsExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// GetData returns the configuration.
func (n *RunTestsNode) GetData() RunTestsData { return n.Data }

// InputSchema is empty: nothing of the step is a template.
func (n *RunTestsNode) InputSchema() []string { return []string{} }

// OutputSchema lists the outputs.
func (n *RunTestsNode) OutputSchema() []string { return []string{"total", "passed", "failed", "tests"} }

// Validate refuses a step that could never choose a test.
func (n *RunTestsNode) Validate() error {
	if len(n.Data.Tags) == 0 && len(n.Data.FlowIDs) == 0 {
		return fmt.Errorf("run_tests node %s: choose a tag or at least one test", n.GetID())
	}
	return nil
}

type slotLenderKey struct{}

// WithSlotLender lets a waiting step lend the run's slot to the tests it waits
// for. lend returns the function that takes the slot back; it blocks until the
// test that holds the slot ended.
func WithSlotLender(ctx context.Context, lend func(context.Context) func()) context.Context {
	return context.WithValue(ctx, slotLenderKey{}, lend)
}

func lendSlot(ctx context.Context) func() {
	if lend, ok := ctx.Value(slotLenderKey{}).(func(context.Context) func()); ok {
		return lend(ctx)
	}
	return func() {}
}

// Execute starts the tests, waits and reports.
func (n *RunTestsNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	started := time.Now()
	base := lookupFlowInput(ctx, runTestsURLInputKey)
	token, hasToken := spi.JobTokenFromContext(ctx.Context())
	if base == "" || !hasToken {
		err := spi.NewUserError(runTestsUnavailableCode, "this run cannot start tests: Echopoint gave it no address for them", nil)
		return n.report(ctx.Inputs, testBatch{}, err, started), err
	}
	call := runTestsCall{url: strings.TrimRight(base, "/") + "/" + url.PathEscape(n.GetID()), token: token}

	timeout := time.Duration(n.Data.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = defaultRunTestsTimeoutMs * time.Millisecond
	}
	waitCtx, cancel := context.WithTimeout(ctx.Context(), timeout)
	defer cancel()

	// PUT is idempotent: Echopoint keys the batch on the run and the step, so a
	// repeat after a lost answer never starts a test twice.
	batch, err := call.until(waitCtx, http.MethodPut)
	late := 0
	if err == nil && batch.Status == runTestsStatusRunning {
		takeBack := lendSlot(waitCtx)
		batch, err = call.wait(waitCtx, batch)
		late = unfinished(batch)
		if err != nil {
			batch = call.cancel(ctx.Context(), batch)
		}
		takeBack()
	}
	if err != nil && waitCtx.Err() != nil && ctx.Context().Err() == nil {
		err = spi.NewUserError(runTestsTimeoutCode,
			fmt.Sprintf("%d of %d tests had not finished after %s, and were stopped", late, batch.Total, timeout), nil)
	}
	if err == nil && batch.Status != runTestsStatusPassed {
		err = spi.NewUserError(runTestsFailedCode, failureMessage(batch), nil)
	}
	return n.report(ctx.Inputs, batch, err, started), err
}

func unfinished(batch testBatch) int {
	return batch.Total - batch.Passed - batch.Failed
}

func failureMessage(batch testBatch) string {
	var names []string
	for _, test := range batch.Tests {
		if test.Status == "failed" || test.Status == "cancelled" {
			names = append(names, "“"+test.FlowName+"”")
		}
	}
	more := ""
	if len(names) > runTestsNamesInFailureMsg {
		more = fmt.Sprintf(" and %d more", len(names)-runTestsNamesInFailureMsg)
		names = names[:runTestsNamesInFailureMsg]
	}
	return fmt.Sprintf("%d of %d tests did not pass: %s%s", batch.Failed, batch.Total, strings.Join(names, ", "), more)
}

func (n *RunTestsNode) report(inputs map[string]any, batch testBatch, err error, started time.Time) spi.AnyResult {
	tests := batch.Tests
	if tests == nil {
		tests = []TestRun{}
	}
	outputs := map[string]any{
		"total": batch.Total, "passed": batch.Passed, "failed": batch.Failed, "tests": tests,
	}
	result := &RunTestsExecutionResult{Tests: tests, DurationMs: time.Since(started).Milliseconds()}
	if err != nil {
		result.BaseExecutionResult = failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindRunTests, Code: spi.ErrorCode(err), Message: spi.SafeErrorMessage(err),
		})
		result.Outputs = outputs
		return result
	}
	result.BaseExecutionResult = spi.BaseExecutionResult{
		NodeID: n.GetID(), DisplayName: n.GetDisplayName(), NodeType: spi.KindRunTests,
		Inputs: inputs, Outputs: outputs, ExecutedAt: time.Now(),
	}
	result.assertionCtx = extractors.NewValueResponseContext(outputs)
	return result
}

type runTestsCall struct{ url, token string }

// wait polls until the batch ends. Each poll also lets Echopoint start the next
// tests, so nothing new starts once this runner is gone.
func (c runTestsCall) wait(ctx context.Context, batch testBatch) (testBatch, error) {
	for batch.Status == runTestsStatusRunning {
		if err := sleepCtx(ctx, runTestsPollInterval); err != nil {
			return batch, err
		}
		next, err := c.until(ctx, http.MethodGet)
		if err != nil {
			return batch, err
		}
		batch = next
	}
	return batch, nil
}

// cancel stops the tests that did not end, also when the run itself was stopped.
func (c runTestsCall) cancel(ctx context.Context, last testBatch) testBatch {
	stopCtx, done := context.WithTimeout(context.WithoutCancel(ctx), runTestsCancelTimeout)
	defer done()
	stopped, err := c.send(stopCtx, http.MethodDelete)
	if err != nil {
		return last
	}
	return stopped
}

// until repeats a call over a passing fault; a refusal ends it.
func (c runTestsCall) until(ctx context.Context, method string) (testBatch, error) {
	for {
		batch, err := c.send(ctx, method)
		if err == nil {
			return batch, nil
		}
		if _, refused := spi.AsUserError(err); refused {
			return batch, err
		}
		if sleepErr := sleepCtx(ctx, runTestsPollInterval); sleepErr != nil {
			return batch, errors.Join(sleepErr, err)
		}
	}
}

func (c runTestsCall) send(ctx context.Context, method string) (testBatch, error) {
	callCtx, done := context.WithTimeout(ctx, runTestsRequestTimeout)
	defer done()
	request, err := http.NewRequestWithContext(callCtx, method, c.url, bytes.NewReader(nil))
	if err != nil {
		return testBatch{}, spi.NewUserError(runTestsUnavailableCode, "could not build the request for the tests", err)
	}
	request.Header.Set("X-Job-Token", c.token)
	spi.TraceContextFromContext(ctx).SetHeaders(request.Header)
	response, err := nodeHTTPClient().Do(request)
	if err != nil {
		return testBatch{}, err
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return testBatch{}, err
	}
	if response.StatusCode == http.StatusOK {
		var batch testBatch
		return batch, json.Unmarshal(raw, &batch)
	}
	var refusal struct {
		Errors []struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if response.StatusCode < http.StatusInternalServerError && json.Unmarshal(raw, &refusal) == nil && len(refusal.Errors) > 0 {
		return testBatch{}, spi.NewUserError(refusal.Errors[0].Code, refusal.Errors[0].Message, nil)
	}
	return testBatch{}, fmt.Errorf("tests %s answered %d", method, response.StatusCode)
}
