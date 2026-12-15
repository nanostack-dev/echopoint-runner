package flowdsl

import (
	"regexp"
	"slices"
	"strings"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"

	"gopkg.in/yaml.v3"
)

// Limits of a bash node; the runner enforces the same.
const (
	maxBashCommandBytes = 64 << 10
	maxBashEnvEntries   = 32
	maxBashTimeoutMs    = 600000
)

var bashEnvKeyPattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// bashReservedEnv are the variables the runner sets itself or refuses because
// they change how bash starts; LD_ and DYLD_ names are refused too.
var bashReservedEnv = []string{"PATH", "HOME", "LANG", "BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "IFS", "PS4"}

// bashSpec is a bash node: one shell command, its environment and its timeout.
type bashSpec struct {
	command string
	env     []pair
	timeout *int
}

// parseBash reads a bash node. The command is not a template: values reach it
// only through env, which the runner passes as environment variables.
func (g *graph) parseBash(node *dslNode, body *yaml.Node) {
	m, ok := g.kindMap(node, body)
	if !ok {
		return
	}
	spec := &bashSpec{}
	commandLine := m.keyLine("command")
	spec.command = g.takeString(m, "command")
	switch {
	case strings.TrimSpace(spec.command) == "":
		g.add(Error, commandLine, "node %q needs command", node.id)
	case len(spec.command) > maxBashCommandBytes:
		g.add(Error, commandLine, "bash node %q: command must not exceed %d bytes", node.id, maxBashCommandBytes)
	case strings.Contains(spec.command, "{{"):
		g.add(Error, commandLine,
			"bash node %q: command must not contain {{ }}: pass values in env and read them as $NAME", node.id)
	}
	if raw, exists := m.take("env"); exists {
		spec.env = g.bashEnv(node, raw)
	}
	spec.timeout = g.takePositive(node, m, "timeout_ms")
	if spec.timeout != nil && *spec.timeout > maxBashTimeoutMs {
		g.add(Error, m.keyLine("timeout_ms"), "node %q timeout_ms must not exceed %d", node.id, maxBashTimeoutMs)
	}
	g.rejectNodeFields(node.id, m)
	node.bash = spec
}

func (g *graph) bashEnv(node *dslNode, raw *yaml.Node) []pair {
	if raw.Kind != yaml.MappingNode {
		g.add(Error, lineOf(raw), "bash node %q env must be a map of NAME: value", node.id)
		return nil
	}
	pairs := g.stringPairs(raw)
	if len(pairs) > maxBashEnvEntries {
		g.add(Error, lineOf(raw), "bash node %q env must have at most %d entries", node.id, maxBashEnvEntries)
	}
	for _, item := range pairs {
		switch {
		case !bashEnvKeyPattern.MatchString(item.key):
			g.add(Error, lineOf(raw), "bash node %q env key %q must match ^[A-Z_][A-Z0-9_]*$", node.id, item.key)
		case slices.Contains(bashReservedEnv, item.key) ||
			strings.HasPrefix(item.key, "LD_") || strings.HasPrefix(item.key, "DYLD_"):
			g.add(Error, lineOf(raw), "bash node %q env key %q is reserved by the runner", node.id, item.key)
		}
		if _, isString := item.val.(string); !isString {
			g.add(Error, lineOf(raw), "bash node %q env %q must be a string", node.id, item.key)
		}
	}
	return pairs
}

// checkBashExpects refuses a status check: a command has an exit code, not a
// status.
func (g *graph) checkBashExpects(node *dslNode, line int) {
	if node.bash == nil {
		return
	}
	for i, check := range node.expects {
		if check.ExtractorType == wire.ExtractorTypeStatusCode {
			g.add(Error, line, "bash node %q: assert #%d: a bash step has no status; assert on $.exit_code",
				node.id, i+1)
		}
	}
}

func bashEnvMap(pairs []pair) *map[string]string {
	if len(pairs) == 0 {
		return nil
	}
	env := make(map[string]string, len(pairs))
	for _, item := range pairs {
		if text, isString := item.val.(string); isString {
			env[item.key] = text
		}
	}
	return &env
}

func lowerBash(n *dslNode) (wire.FlowNode, error) {
	var node wire.FlowNode
	err := node.FromBashFlowNode(wire.BashFlowNode{
		Id:          n.id,
		Type:        wire.BashFlowNodeTypeBash,
		DisplayName: n.display,
		RunWhen:     runWhenOf(n.runWhen),
		Assertions:  baseAssertions(n),
		Outputs:     extractorOutputs(n.outputs),
		Data: wire.BashNodeData{
			Command:   n.bash.command,
			Env:       bashEnvMap(n.bash.env),
			TimeoutMs: n.bash.timeout,
		},
	})
	return node, err
}

func addBash(body *mapBuilder, node wire.FlowNode) error {
	data, err := node.AsBashFlowNode()
	if err != nil {
		return err
	}
	spec := newMap()
	spec.str("command", data.Data.Command)
	if data.Data.Env != nil {
		if env := stringMapNode(*data.Data.Env); env != nil {
			spec.raw("env", env)
		}
	}
	addInt(spec, "timeout_ms", data.Data.TimeoutMs)
	body.raw(kindBash, spec.node)
	return nil
}

// bashOutputs are the outputs every bash node publishes for references.
var bashOutputs = []string{"exit_code", "stdout", "stderr", "stdout_truncated", "stderr_truncated", "duration_ms"}
