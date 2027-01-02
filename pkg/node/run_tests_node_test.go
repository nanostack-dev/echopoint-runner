package node_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	testsAddress = "https://echopoint.test/runner/jobs/job/tests"
	stopAnswer   = 3 * time.Second
)

// fakeTests is an Echopoint whose batch moves with the clock. state gives the batch
// at a time since the start, and stop the answer to a stop; without one the tests are cancelled.
type fakeTests struct {
	startErr error
	state    func(since time.Duration) (node.TestBatch, error)
	stop     func(since time.Duration) (node.TestBatch, error)

	started   time.Time
	addresses []string
	calls     []string // "start", "read", "stop"
	reads     []time.Duration
	stopCtx   error // the error of the context that the stop ran on
}

func (f *fakeTests) call(name, address string) {
	f.calls = append(f.calls, name)
	f.addresses = append(f.addresses, address)
}

func (f *fakeTests) StartTests(ctx context.Context, address string) (node.TestBatch, error) {
	f.call("start", address)
	f.started = time.Now()
	if f.startErr != nil {
		return node.TestBatch{}, f.startErr
	}
	if f.state == nil { // no answer ever comes
		<-ctx.Done()
		return node.TestBatch{}, ctx.Err()
	}
	return f.state(0)
}

func (f *fakeTests) ReadTests(_ context.Context, address string) (node.TestBatch, error) {
	f.call("read", address)
	since := time.Since(f.started)
	f.reads = append(f.reads, since)
	return f.state(since)
}

func (f *fakeTests) StopTests(ctx context.Context, address string) (node.TestBatch, error) {
	f.call("stop", address)
	f.stopCtx = ctx.Err()
	if f.stop != nil {
		return f.stop(time.Since(f.started))
	}
	return node.TestBatch{Status: "cancelled"}, nil
}

func (f *fakeTests) stops() int {
	stops := 0
	for _, call := range f.calls {
		if call == "stop" {
			stops++
		}
	}
	return stops
}

func runningUntil(end time.Duration, last node.TestBatch) func(time.Duration) (node.TestBatch, error) {
	return func(since time.Duration) (node.TestBatch, error) {
		if since < end {
			return node.TestBatch{Status: "running", Total: last.Total}, nil
		}
		return last, nil
	}
}

func notStarted(time.Duration) (node.TestBatch, error) {
	return node.TestBatch{}, spi.NewUserError("TESTS_NOT_STARTED", "This step started no tests.", nil)
}

func decodeRunTests(t *testing.T, id, data string) node.AnyNode {
	t.Helper()
	decoded, err := node.UnmarshalNode(fmt.Appendf(nil,
		`{"id":%q,"type":"run_tests","display_name":"Run tests","data":%s}`, id, data))
	require.NoError(t, err)
	return decoded
}

func testsContext(ctx context.Context, batches node.TestBatches) spi.ExecutionContext {
	return spi.ExecutionContext{
		Ctx:        spi.WithJobToken(node.WithTestBatches(ctx, batches), "job-token"),
		FlowInputs: map[string]any{"run_tests.url": testsAddress},
	}
}

// runTests runs a run_tests node against fake and returns its result as it is reported.
func runTests(ctx context.Context, t *testing.T, fake *fakeTests, data string) (map[string]any, error) {
	t.Helper()
	result, err := decodeRunTests(t, "tests", data).Execute(testsContext(ctx, fake))
	return reported(t, result), err
}

func reported(t *testing.T, result spi.AnyResult) map[string]any {
	t.Helper()
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	var fields map[string]any
	require.NoError(t, json.Unmarshal(raw, &fields))
	return fields
}

func requireCode(t *testing.T, result map[string]any, err error, code, message string) {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, code, result["error_code"])
	assert.Equal(t, message, result["error_message"])
}

func TestRunTestsPublishesTheCountsAndTheTests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		duration := int64(1200)
		fake := &fakeTests{state: runningUntil(4*time.Second, node.TestBatch{
			Status: "passed", Total: 1, Passed: 1, Tests: []node.TestRun{{
				FlowID: "f1", FlowName: "Login", WorkspaceID: "ws", ExecutionID: "e1", Status: "passed",
				StartedAt: "2027-01-02T10:00:00Z", DurationMs: &duration,
			}},
		})}
		result, err := runTests(t.Context(), t, fake, `{"tags":["anchor"],"parallel":2}`)
		require.NoError(t, err)
		assert.Equal(t, "run_tests", result["node_type"])
		assert.Equal(t, map[string]any{
			"total": 1.0, "passed": 1.0, "failed": 0.0,
			"tests": []any{map[string]any{
				"flow_id": "f1", "flow_name": "Login", "workspace_id": "ws", "execution_id": "e1",
				"status": "passed", "started_at": "2027-01-02T10:00:00Z", "duration_ms": 1200.0,
			}},
		}, result["outputs"])
		assert.Zero(t, fake.stops())
	})
}

func TestRunTestsAddressesItsNodeEscaped(t *testing.T) {
	fake := &fakeTests{state: runningUntil(0, node.TestBatch{Status: "passed", Total: 1, Passed: 1})}
	ctx := testsContext(t.Context(), fake)
	ctx.FlowInputs["run_tests.url"] = testsAddress + "/"
	_, err := decodeRunTests(t, "a/b c", `{}`).Execute(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{testsAddress + "/a%2Fb%20c"}, fake.addresses)
}

func TestRunTestsReadsLessOftenWhileNothingEnds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fake := &fakeTests{state: func(since time.Duration) (node.TestBatch, error) {
			switch {
			case since < 12*time.Second:
				return node.TestBatch{Status: "running", Total: 2}, nil
			case since < 14*time.Second:
				return node.TestBatch{Status: "running", Total: 2, Passed: 1}, nil
			}
			return node.TestBatch{Status: "passed", Total: 2, Passed: 2}, nil
		}}
		_, err := runTests(t.Context(), t, fake, `{}`)
		require.NoError(t, err)
		assert.Equal(t, []time.Duration{
			1 * time.Second, 3 * time.Second, 6 * time.Second, 9 * time.Second, 12 * time.Second,
			13 * time.Second, 15 * time.Second, // a test ended: the next one can start
		}, fake.reads)
	})
}

func TestRunTestsNamesTheTestsThatDidNotPass(t *testing.T) {
	failed := func(name string) node.TestRun { return node.TestRun{FlowName: name, Status: "failed"} }
	long := strings.Repeat("é", 200)
	tests := []struct {
		name    string
		batch   node.TestBatch
		message string
	}{
		{"one", node.TestBatch{Status: "failed", Total: 2, Passed: 1, Failed: 1, Tests: []node.TestRun{
			{FlowName: "Login", Status: "passed"}, failed("Pay"),
		}}, `1 of 2 tests did not pass: "Pay"`},
		{"many", node.TestBatch{Status: "failed", Total: 9, Failed: 5, Tests: []node.TestRun{
			failed("a"), {FlowName: "b", Status: "cancelled"}, failed("c"), failed("d"), failed("e"),
		}}, `5 of 9 tests did not pass: "a", "b", "c" and 2 more; 4 did not finish`},
		{"a long name", node.TestBatch{Status: "failed", Total: 1, Failed: 1, Tests: []node.TestRun{failed(long)}},
			`1 of 1 tests did not pass: "` + strings.Repeat("é", 80) + `…"`},
		{"stopped by Echopoint", node.TestBatch{Status: "cancelled", Total: 3, Passed: 1},
			`the tests were stopped: 1 of 3 had passed`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &fakeTests{state: runningUntil(0, test.batch)}
			result, err := runTests(t.Context(), t, fake, `{}`)
			requireCode(t, result, err, "TESTS_FAILED", test.message)
			_, isUserError := spi.AsUserError(err)
			assert.True(t, isUserError)
			outputs, _ := result["outputs"].(map[string]any)
			assert.InDelta(t, test.batch.Failed, outputs["failed"], 0)
			assert.Zero(t, fake.stops(), "the tests have ended")
		})
	}
}

func TestRunTestsTimeoutStopsTheTests(t *testing.T) {
	running := func(time.Duration) (node.TestBatch, error) {
		return node.TestBatch{Status: "running", Total: 7, Passed: 1, Failed: 1, Tests: []node.TestRun{
			{Status: "passed"}, {Status: "failed"}, {Status: "not_started"},
			{Status: "queued"}, {Status: "starting"}, {Status: "waiting"}, {Status: "running"},
		}}, nil
	}
	down := func(time.Duration) (node.TestBatch, error) { return node.TestBatch{}, errors.New("down") }
	tests := []struct {
		name    string
		fake    *fakeTests
		message string
	}{
		{"stopped", &fakeTests{state: running}, "4 of 7 tests had not ended after 5s and were stopped"},
		{"no answer to the stop", &fakeTests{state: running, stop: down},
			"4 of 7 tests had not ended after 5s; Echopoint did not confirm that it stopped them"},
		{"no answer to the start", &fakeTests{}, "Echopoint did not confirm within 5s that it started the tests"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				result, err := runTests(t.Context(), t, test.fake, `{"timeout_ms":5000}`)
				requireCode(t, result, err, "TESTS_TIMEOUT", test.message)
				assert.Equal(t, 5*time.Second, time.Since(started))
				assert.Equal(t, 1, test.fake.stops())
				assert.NoError(t, test.fake.stopCtx)
			})
		})
	}
}

// The run keeps time for the stop and for the steps after a failure. A Cloud run lasts as long
// as the default timeout.
func TestRunTestsTimesOutBeforeTheRunReachesItsLimit(t *testing.T) {
	const left = " (the time that the run had left)"
	tests := map[string]struct {
		limit, timeout time.Duration
		data, waited   string
	}{
		"the default":         {10 * time.Minute, 585 * time.Second, `{}`, "9m45s" + left},
		"little time left":    {20 * time.Second, 18 * time.Second, `{"timeout_ms":60000}`, "18s" + left},
		"more than it needs":  {10 * time.Minute, 5 * time.Second, `{"timeout_ms":5000}`, "5s"},
		"as much as it needs": {20 * time.Second, 18 * time.Second, `{"timeout_ms":18000}`, "18s"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), test.limit)
				defer cancel()
				fake := &fakeTests{
					state: func(time.Duration) (node.TestBatch, error) {
						return node.TestBatch{
							Status: "running",
							Total:  1,
							Tests:  []node.TestRun{{Status: "running"}},
						}, nil
					},
					// The limit can pass during the stop: the tests still ran out of time first.
					stop: func(time.Duration) (node.TestBatch, error) {
						time.Sleep(stopAnswer)
						return node.TestBatch{Status: "cancelled", Total: 1}, nil
					},
				}
				result, err := runTests(ctx, t, fake, test.data)
				requireCode(t, result, err, "TESTS_TIMEOUT",
					"1 of 1 tests had not ended after "+test.waited+" and were stopped")
				assert.Equal(t, test.timeout+stopAnswer, time.Since(fake.started))
			})
		})
	}
}

// A call would only use up the time that the cleanup steps of the run have.
func TestRunTestsCallsNobodyInARunThatHasEnded(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	fake := &fakeTests{stop: notStarted}
	result, err := runTests(ctx, t, fake, `{}`)
	requireCode(t, result, err, "RUN_TESTS_STOPPED", "the run stopped before its tests ended")
	assert.Empty(t, fake.calls)
}

func TestRunTestsWaitsTenMinutesByDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		fake := &fakeTests{state: runningUntil(time.Hour, node.TestBatch{})}
		_, err := runTests(t.Context(), t, fake, `{}`)
		require.Error(t, err)
		assert.Equal(t, 10*time.Minute, time.Since(started))
	})
}

// The last test can end after the last read and before the stop.
func TestRunTestsTakesTheVerdictThatTheStopFinds(t *testing.T) {
	tests := map[string]struct {
		batch         node.TestBatch
		code, message string
	}{
		"passed": {batch: node.TestBatch{Status: "passed", Total: 2, Passed: 2}},
		"failed": {
			node.TestBatch{Status: "failed", Total: 2, Passed: 1, Failed: 1, Tests: []node.TestRun{
				{FlowName: "Login", Status: "passed"}, {FlowName: "Pay", Status: "failed"},
			}},
			"TESTS_FAILED", `1 of 2 tests did not pass: "Pay"`,
		},
		"a pass that the counts deny": {
			node.TestBatch{Status: "passed", Total: 3, Passed: 1, Failed: 2},
			"RUN_TESTS_UNAVAILABLE", "Echopoint did not answer about the tests as expected: " +
				`the tests have the status "passed" with 1 passed and 2 failed of 3`,
		},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake := &fakeTests{
					state: runningUntil(time.Hour, node.TestBatch{Total: 2}),
					stop:  func(time.Duration) (node.TestBatch, error) { return test.batch, nil },
				}
				result, err := runTests(t.Context(), t, fake, `{"timeout_ms":5000}`)
				if test.code == "" {
					require.NoError(t, err)
				} else {
					requireCode(t, result, err, test.code, test.message)
				}
				outputs, _ := result["outputs"].(map[string]any)
				assert.InDelta(t, test.batch.Passed, outputs["passed"], 0)
			})
		})
	}
}

// Echopoint can still be choosing the tests when the node gives up: it then stores them after
// the first stop.
func TestRunTestsStopsTestsThatStartAfterTheTimeout(t *testing.T) {
	const noStart = "Echopoint did not confirm within 5s that it started the tests"
	from := func(stored time.Duration) func(time.Duration) (node.TestBatch, error) {
		return func(since time.Duration) (node.TestBatch, error) {
			if since < stored {
				return notStarted(since)
			}
			return node.TestBatch{Status: "cancelled", Total: 2}, nil
		}
	}
	tests := map[string]struct {
		stored, ended time.Duration
		stops         int
		message       string
	}{
		"soon":  {7 * time.Second, 8 * time.Second, 3, noStart},
		"never": {time.Hour, 20 * time.Second, 7, noStart + "; Echopoint did not confirm that it stopped them"},
	}
	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				fake := &fakeTests{stop: from(test.stored)}
				result, err := runTests(t.Context(), t, fake, `{"timeout_ms":5000}`)
				requireCode(t, result, err, "TESTS_TIMEOUT", test.message)
				assert.Equal(t, test.stops, fake.stops())
				assert.Equal(t, test.ended, time.Since(fake.started))
			})
		})
	}
	t.Run("the start has its answer", func(t *testing.T) {
		fake := &fakeTests{startErr: errors.New("control plane error (400)"), stop: notStarted}
		_, err := runTests(t.Context(), t, fake, `{}`)
		require.EqualError(t, err, "control plane error (400)")
		assert.Equal(t, 1, fake.stops())
	})
}

// Whichever call learns it, the node waits for the run to end: until then the engine would start
// the steps that follow a failure.
func TestRunTestsEndsWithTheRunThatEchopointEnded(t *testing.T) {
	running := node.TestBatch{Status: "running", Total: 1}
	for last, calls := range map[string][]string{
		"start": {"start"}, "read": {"start", "read"}, "stop": {"start", "read", "read", "stop"},
	} {
		t.Run(last, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				over := func() error {
					time.AfterFunc(time.Second, cancel)
					return fmt.Errorf("%w: 401", node.ErrRunOver)
				}
				fake := &fakeTests{
					state: func(since time.Duration) (node.TestBatch, error) {
						if last == "start" || last == "read" && since > 0 {
							return node.TestBatch{}, over()
						}
						return running, nil
					},
					stop: func(time.Duration) (node.TestBatch, error) { return node.TestBatch{}, over() },
				}
				result, err := runTests(ctx, t, fake, `{"timeout_ms":5000}`)
				require.ErrorIs(t, err, context.Canceled)
				requireCode(t, result, err, "RUN_TESTS_STOPPED", "the run stopped before its tests ended")
				assert.Equal(t, calls, fake.calls)
			})
		})
	}
}

func TestRunTestsStopsTheTestsOfACancelledRun(t *testing.T) {
	for name, state := range map[string]func(time.Duration) (node.TestBatch, error){
		"while it waits": runningUntil(time.Hour, node.TestBatch{}), "while it starts": nil,
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(10*time.Second, cancel)
				fake := &fakeTests{state: state}
				result, err := runTests(ctx, t, fake, `{}`)
				require.ErrorIs(t, err, context.Canceled)
				requireCode(t, result, err, "RUN_TESTS_STOPPED", "the run stopped before its tests ended")
				assert.Equal(t, 1, fake.stops())
				assert.NoError(t, fake.stopCtx, "the stop must not run on the cancelled context")
			})
		})
	}
}

func TestRunTestsShowsARefusalWithItsOwnCode(t *testing.T) {
	refusal := spi.NewUserError("TESTS_NOT_FOUND", "no test has the tag anchor", nil)
	t.Run("of the start", func(t *testing.T) {
		fake := &fakeTests{startErr: refusal}
		result, err := runTests(t.Context(), t, fake, `{}`)
		requireCode(t, result, err, "TESTS_NOT_FOUND", "no test has the tag anchor")
		assert.Equal(t, []string{"start"}, fake.calls, "nothing started, so nothing to stop")
		assert.Equal(t, map[string]any{"total": 0.0, "passed": 0.0, "failed": 0.0, "tests": []any{}}, result["outputs"])
	})
	t.Run("while it waits", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fake := &fakeTests{state: func(since time.Duration) (node.TestBatch, error) {
				if since == 0 {
					return node.TestBatch{Status: "running", Total: 1}, nil
				}
				return node.TestBatch{}, refusal
			}}
			result, err := runTests(t.Context(), t, fake, `{}`)
			requireCode(t, result, err, "TESTS_NOT_FOUND", "no test has the tag anchor")
			assert.Equal(t, []string{"start", "read", "stop"}, fake.calls)
		})
	})
}

// An answer that the runner cannot read is a fault of the two programs and not of the flow's
// author. Tests may run by then.
func TestRunTestsStopsTheTestsAfterAnAnswerItCannotRead(t *testing.T) {
	tests := map[string]*fakeTests{
		"decode the tests: unexpected end of JSON input": {
			startErr: errors.New("decode the tests: unexpected end of JSON input"),
		},
		`the tests have the status "paused", which this runner does not know`: {
			state: runningUntil(0, node.TestBatch{Status: "paused", Total: 1}),
		},
		`the tests have the status "passed" with 0 passed and 0 failed of 0`: {
			state: runningUntil(0, node.TestBatch{Status: "passed"}),
		},
		`the tests have the status "passed" with 1 passed and 2 failed of 3`: {
			state: runningUntil(0, node.TestBatch{Status: "passed", Total: 3, Passed: 1, Failed: 2}),
		},
	}
	for message, fake := range tests {
		t.Run(message, func(t *testing.T) {
			result, err := runTests(t.Context(), t, fake, `{}`)
			requireCode(t, result, err, "RUN_TESTS_UNAVAILABLE",
				"Echopoint did not answer about the tests as expected: "+message)
			_, isUserError := spi.AsUserError(err)
			assert.False(t, isUserError)
			assert.Equal(t, 1, fake.stops())
		})
	}
}

func TestRunTestsNeedsARunThatEchopointStarted(t *testing.T) {
	fake := &fakeTests{state: runningUntil(0, node.TestBatch{Status: "passed"})}
	whole := testsContext(t.Context(), fake)
	noToken := whole
	noToken.Ctx = node.WithTestBatches(t.Context(), fake)
	for name, ctx := range map[string]spi.ExecutionContext{
		"no input":  {Ctx: whole.Ctx},
		"no token":  noToken,
		"no client": {Ctx: spi.WithJobToken(t.Context(), "job-token"), FlowInputs: whole.FlowInputs},
		"nothing":   {},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := decodeRunTests(t, "tests", `{"tags":["anchor"]}`).Execute(ctx)
			requireCode(
				t,
				reported(t, result),
				err,
				"RUN_TESTS_UNAVAILABLE",
				"this run cannot run tests: the step works only in a run that Echopoint started, at the top level of its flow",
			)
			assert.Empty(t, fake.calls)
		})
	}
}

func TestRunTestsRefusesATimeoutOutOfRange(t *testing.T) {
	for _, timeout := range []string{"-1", "999", "3600001"} {
		_, err := node.UnmarshalNode([]byte(
			`{"id":"tests","type":"run_tests","display_name":"Run tests","data":{"timeout_ms":` + timeout + `}}`))
		require.ErrorContains(t, err, "timeout_ms must be between 1000 and 3600000", timeout)
	}
}
