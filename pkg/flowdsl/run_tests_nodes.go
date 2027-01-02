package flowdsl

import (
	"slices"

	"github.com/google/uuid"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"

	"gopkg.in/yaml.v3"
)

// Limits of a run_tests node; Echopoint enforces the same.
const (
	maxRunTestsFlowIDs   = 200
	maxRunTestsParallel  = 50
	minRunTestsTimeoutMs = 1000
	maxRunTestsTimeoutMs = 3600000
)

// runTestsSpec is a run_tests node: the tests to run and how to run them. None of
// it is a template.
type runTestsSpec struct {
	tags        []string
	tagMatch    string
	flowIDs     []uuid.UUID
	workspace   string
	environment string
	runner      string
	parallel    *int
	minTests    *int
	onFailure   string
	timeout     *int
}

func (g *graph) parseRunTests(node *dslNode, body *yaml.Node) {
	switch {
	case g.inline:
		g.add(Error, lineOf(body), "node %q: run_tests is not allowed inside a loop or poll body", node.id)
		return
	case g.role != string(wire.FlowRoleAutomation):
		g.add(
			Error,
			lineOf(body),
			"node %q: run_tests is allowed only in an automation: write role: automation",
			node.id,
		)
	}
	m, ok := g.kindMap(node, body)
	if !ok {
		return
	}
	spec := &runTestsSpec{}
	tagsLine := m.keyLine("tags")
	spec.tags = g.takeStringList(m, "tags")
	if count := g.checkTagNames(spec.tags, tagsLine); count > maxTagsPerFlow {
		g.add(Error, tagsLine, "node %q may have at most %d tags, got %d", node.id, maxTagsPerFlow, count)
	}
	spec.tagMatch = g.takeOneOf(node, m, "tag_match_mode", "any", "all")
	spec.flowIDs = g.takeFlowIDs(node, m)
	if len(spec.tags) == 0 && len(spec.flowIDs) == 0 {
		g.add(Error, m.line, "node %q run_tests needs tags or flow_ids", node.id)
	}
	spec.workspace = g.takeText(m, "workspace_id")
	spec.environment = g.takeText(m, "environment_key")
	spec.runner = g.takeOneOf(node, m, "runner_type", "cloud", "self_hosted")
	spec.parallel = g.takePositive(node, m, "parallel")
	if spec.parallel != nil && *spec.parallel > maxRunTestsParallel {
		g.add(Error, m.keyLine("parallel"), "node %q parallel must not exceed %d", node.id, maxRunTestsParallel)
	}
	spec.minTests = g.takePositive(node, m, "min_tests")
	spec.onFailure = g.takeOneOf(node, m, "on_failure", "run_all", "stop")
	spec.timeout = g.takePositive(node, m, "timeout_ms")
	if spec.timeout != nil && (*spec.timeout < minRunTestsTimeoutMs || *spec.timeout > maxRunTestsTimeoutMs) {
		g.add(Error, m.keyLine("timeout_ms"), "node %q timeout_ms must be between %d and %d",
			node.id, minRunTestsTimeoutMs, maxRunTestsTimeoutMs)
	}
	g.rejectNodeFields(node.id, m)
	node.runTests = spec
}

// takeOneOf reads an optional string with two allowed values.
func (g *graph) takeOneOf(node *dslNode, m ymap, key, first, second string) string {
	if _, present := m.val[key]; !present {
		return ""
	}
	line := m.keyLine(key)
	value := g.takeString(m, key)
	if value != first && value != second {
		g.add(Error, line, "node %q %s must be %s or %s", node.id, key, first, second)
	}
	return value
}

func (g *graph) takeFlowIDs(node *dslNode, m ymap) []uuid.UUID {
	line := m.keyLine("flow_ids")
	items := g.takeStringList(m, "flow_ids")
	if len(items) > maxRunTestsFlowIDs {
		g.add(Error, line, "node %q may have at most %d flow_ids, got %d", node.id, maxRunTestsFlowIDs, len(items))
	}
	ids := make([]uuid.UUID, 0, len(items))
	for _, item := range items {
		id, err := uuid.Parse(item)
		if err != nil {
			g.add(Error, line, "node %q flow_ids: %q is not a flow id", node.id, item)
		}
		ids = append(ids, id)
	}
	return ids
}

// checkRunTestsExpects refuses a status check: the step has counts, not a status.
func (g *graph) checkRunTestsExpects(node *dslNode, line int) {
	if node.kind != kindRunTests {
		return
	}
	for i, check := range node.expects {
		if check.ExtractorType == wire.ExtractorTypeStatusCode {
			g.add(Error, line, "run_tests node %q: assert #%d: the step has no status; assert on $.passed or $.total",
				node.id, i+1)
		}
	}
}

func lowerRunTests(n *dslNode) (wire.FlowNode, error) {
	spec := n.runTests
	var node wire.FlowNode
	err := node.FromRunTestsFlowNode(wire.RunTestsFlowNode{
		Id:          n.id,
		Type:        wire.RunTestsFlowNodeTypeRunTests,
		DisplayName: n.display,
		RunWhen:     runWhenOf(n.runWhen),
		Assertions:  baseAssertions(n),
		Outputs:     extractorOutputs(n.outputs),
		Data: wire.RunTestsNodeData{
			Tags:           slices.Clone(spec.tags),
			TagMatchMode:   wire.TagMatchMode(spec.tagMatch),
			FlowIds:        slices.Clone(spec.flowIDs),
			WorkspaceId:    spec.workspace,
			EnvironmentKey: spec.environment,
			RunnerType:     wire.RunnerType(spec.runner),
			Parallel:       spec.parallel,
			MinTests:       spec.minTests,
			OnFailure:      wire.RunTestsNodeDataOnFailure(spec.onFailure),
			TimeoutMs:      spec.timeout,
		},
	})
	return node, err
}

func addRunTests(body *mapBuilder, node wire.FlowNode) error {
	stored, err := node.AsRunTestsFlowNode()
	if err != nil {
		return err
	}
	data := stored.Data
	spec := newMap()
	if len(data.Tags) > 0 {
		spec.raw("tags", stringSeq(data.Tags))
	}
	addText(spec, "tag_match_mode", string(data.TagMatchMode))
	if len(data.FlowIds) > 0 {
		ids := make([]string, 0, len(data.FlowIds))
		for _, id := range data.FlowIds {
			ids = append(ids, id.String())
		}
		spec.raw("flow_ids", stringSeq(ids))
	}
	addText(spec, "workspace_id", data.WorkspaceId)
	addText(spec, "environment_key", data.EnvironmentKey)
	addText(spec, "runner_type", string(data.RunnerType))
	addInt(spec, "parallel", data.Parallel)
	addInt(spec, "min_tests", data.MinTests)
	addText(spec, "on_failure", string(data.OnFailure))
	addInt(spec, "timeout_ms", data.TimeoutMs)
	body.raw(kindRunTests, spec.node)
	return nil
}

// runTestsOutputs are the outputs every run_tests node publishes for references.
var runTestsOutputs = []string{"total", "passed", "failed", "tests"}
