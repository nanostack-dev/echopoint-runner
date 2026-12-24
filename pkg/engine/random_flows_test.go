package engine_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/edge"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
)

// randomNode ends the way outcome says and publishes the output "out" when it
// passes.
type randomNode struct {
	id      string
	runWhen spi.RunWhen
	inputs  []string
	outcome string
	ran     func(id string)
}

func (n *randomNode) GetID() string                            { return n.id }
func (n *randomNode) GetDisplayName() string                   { return n.id }
func (n *randomNode) GetType() spi.Kind                        { return spi.KindRequest }
func (n *randomNode) GetRunWhen() spi.RunWhen                  { return n.runWhen }
func (n *randomNode) InputSchema() []string                    { return n.inputs }
func (n *randomNode) OutputSchema() []string                   { return []string{"out"} }
func (n *randomNode) GetAssertions() []node.CompositeAssertion { return nil }
func (n *randomNode) GetOutputs() []node.Output                { return nil }

func (n *randomNode) Execute(ec spi.ExecutionContext) (spi.AnyResult, error) {
	n.ran(n.id)
	switch n.outcome {
	case "panic":
		panic("defect")
	case "error":
		return nil, errors.New("failed without a result")
	case "fail":
		result := &node.RequestExecutionResult{
			NodeID:      n.id,
			DisplayName: n.id,
			NodeType:    n.GetType(),
			ExecutedAt:  time.Now(),
		}
		err := spi.NewUserError("ASSERTION_FAILED", "assertion failed", nil)
		result.Fail(err, "")
		return result, err
	default:
		return &node.RequestExecutionResult{
			NodeID: n.id, DisplayName: n.id, NodeType: n.GetType(), Inputs: ec.Inputs,
			Outputs: map[string]any{"out": n.id}, ExecutedAt: time.Now(),
		}, nil
	}
}

type randomFlow struct {
	nodes []*randomNode
	edges []edge.Edge
}

func pick(random *rand.Rand, weighted ...string) string {
	return weighted[random.IntN(len(weighted))]
}

// newRandomFlow draws a flow of up to 12 steps. An edge goes from an earlier
// step to a later one, so there is no cycle; a step may read the output of an
// earlier step, connected or not, or an input that does not exist.
func newRandomFlow(random *rand.Rand) randomFlow {
	var drawn randomFlow
	for i := range 2 + random.IntN(11) {
		current := &randomNode{
			id:      fmt.Sprintf("n%02d", i),
			runWhen: spi.RunWhen(pick(random, "on_success", "on_success", "always")),
			outcome: pick(random, "pass", "pass", "pass", "pass", "fail", "error", "panic"),
		}
		for j := range i {
			if random.IntN(3) == 0 {
				drawn.edges = append(drawn.edges, edge.Edge{
					ID: fmt.Sprintf("e%d-%d", j, i), Source: drawn.nodes[j].id, Target: current.id,
					Type: edge.Type(pick(random, "success", "success", "failure")),
				})
			}
		}
		if i > 0 && random.IntN(4) == 0 {
			current.inputs = []string{pick(random, "absent", drawn.nodes[random.IntN(i)].id+".out")}
		}
		drawn.nodes = append(drawn.nodes, current)
	}
	return drawn
}

func (f randomFlow) String() string {
	var text strings.Builder
	for _, n := range f.nodes {
		fmt.Fprintf(&text, "%s %s %s reads %v\n", n.id, n.runWhen, n.outcome, n.inputs)
	}
	for _, e := range f.edges {
		fmt.Fprintf(&text, "%s --%s--> %s\n", e.Source, e.Type, e.Target)
	}
	return text.String()
}

// randomRun is what one run did, step by step.
type randomRun struct {
	result   *spi.FlowExecutionResult
	ran      map[string]int
	started  map[string]int
	finished map[string]int
}

type countingObserver struct {
	engine.NoopObserver

	run *randomRun
}

func (o countingObserver) NodeStarted(evt engine.NodeStartedEvent)   { o.run.started[evt.NodeID]++ }
func (o countingObserver) NodeFinished(evt engine.NodeFinishedEvent) { o.run.finished[evt.NodeID]++ }

func (f randomFlow) execute(t *testing.T) *randomRun {
	t.Helper()
	run := &randomRun{ran: map[string]int{}, started: map[string]int{}, finished: map[string]int{}}
	var mu sync.Mutex
	nodes := make([]node.AnyNode, len(f.nodes))
	for i, n := range f.nodes {
		n.ran = func(id string) {
			mu.Lock()
			defer mu.Unlock()
			run.ran[id]++
		}
		nodes[i] = n
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		run.result, _ = engine.ExecuteFlowDefinition(
			flow.Flow{Nodes: nodes, Edges: f.edges}, nil, &engine.Options{Observer: countingObserver{run: run}},
		)
	}()
	select {
	case <-done:
		return run
	case <-time.After(10 * time.Second):
		t.Fatalf("the run never ended:\n%s", f)
		return nil
	}
}

func (r *randomRun) failed(id string) bool {
	result := r.result.ExecutionResults[id]
	return result != nil && result.GetError() != nil
}

// problems lists the promises of the engine this run broke.
func (f randomFlow) problems(run *randomRun) []string {
	var broken []string
	report := func(format string, args ...any) { broken = append(broken, fmt.Sprintf(format, args...)) }
	anyFailed := false
	for _, n := range f.nodes {
		result := run.result.ExecutionResults[n.id]
		if result == nil {
			report("%s has no result", n.id)
			continue
		}
		base, _ := skippedBaseOf(result)
		skipped := base.SkipReason != nil
		failed := run.failed(n.id)
		anyFailed = anyFailed || failed
		if run.finished[n.id] != 1 {
			report("%s finished %d times", n.id, run.finished[n.id])
		}
		if run.ran[n.id] > 1 {
			report("%s ran %d times", n.id, run.ran[n.id])
		}
		if skipped && (failed || run.ran[n.id] > 0 || run.started[n.id] > 0) {
			report("%s is skipped, yet it ran or failed", n.id)
		}
		if failed && (base.ErrorCode == nil || base.ErrorMsg == nil || *base.ErrorMsg == "") {
			report("%s failed without a code or a message", n.id)
		}
		if n.outcome != "pass" && run.ran[n.id] == 1 && !failed {
			report("%s ended with %s, yet it is not failed", n.id, n.outcome)
		}
		f.judgeSchedule(n, run, report)
	}
	if run.result.Success == anyFailed {
		report("success is %v, yet a step failed: %v", run.result.Success, anyFailed)
	}
	return broken
}

// judgeSchedule checks that the step ran when it had to, from its incoming
// edges alone.
func (f randomFlow) judgeSchedule(n *randomNode, run *randomRun, report func(string, ...any)) {
	incoming, live, upstreamFailed := 0, false, false
	for _, e := range f.edges {
		if e.Target != n.id {
			continue
		}
		incoming++
		sourceRan := run.ran[e.Source] == 1 || run.failed(e.Source)
		if e.Type == edge.TypeFailure {
			live = live || run.failed(e.Source)
		} else {
			live = live || sourceRan
		}
		upstreamFailed = upstreamFailed || run.failed(e.Source)
	}
	ran := run.ran[n.id] == 1
	switch {
	case n.runWhen == spi.RunWhenAlways && len(n.inputs) == 0 && (live || incoming == 0) && !ran:
		report("cleanup %s did not run", n.id)
	case n.runWhen == spi.RunWhenOnSuccess && upstreamFailed && ran:
		report("%s ran below a failed step", n.id)
	case incoming > 0 && !live && f.onlyFailureEdges(n.id) && ran:
		report("%s ran, yet no step it handles failed", n.id)
	}
}

func (f randomFlow) onlyFailureEdges(id string) bool {
	return !slices.ContainsFunc(f.edges, func(e edge.Edge) bool {
		return e.Target == id && e.Type != edge.TypeFailure
	})
}

// Whatever the shape of a flow and whichever of its steps fail, break or miss
// an input, at once or in turn, a run ends, every step has one result, the
// cleanup and failure handlers run, and the run passes only when no step failed.
func TestRandomFlowsKeepThePromisesOfTheEngine(t *testing.T) {
	previous := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	t.Cleanup(func() { zerolog.SetGlobalLevel(previous) })

	for seed := range uint64(3000) {
		drawn := newRandomFlow(rand.New(rand.NewPCG(seed, 0)))
		require.Empty(t, drawn.problems(drawn.execute(t)), "seed %d:\n%s", seed, drawn)
	}
}
