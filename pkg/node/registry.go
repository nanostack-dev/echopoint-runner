package node

import (
	"encoding/json"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Decoder builds a typed node from its raw JSON.
type Decoder func([]byte) (AnyNode, error)

// SkippedResultFactory builds the kind's skipped execution result from a shared
// base, so the engine doesn't switch on node type to construct skips.
type SkippedResultFactory func(base spi.BaseExecutionResult) spi.AnyResult

type nodeKind struct {
	decode     Decoder
	newSkipped SkippedResultFactory
}

// nodeKinds is the node-kind registry. Built-ins register below; a new kind is
// one RegisterNodeKind call (decoder + skipped factory) plus its Execute — no
// edits to UnmarshalNode or the engine's skip logic.
//
//nolint:gochecknoglobals // immutable-after-init node-kind registry
var nodeKinds = map[spi.Kind]nodeKind{}

// RegisterNodeKind registers how to decode a node type and build its skipped
// result. Call from an init().
func RegisterNodeKind(nodeType spi.Kind, decode Decoder, newSkipped SkippedResultFactory) {
	nodeKinds[nodeType] = nodeKind{decode: decode, newSkipped: newSkipped}
}

// NewSkippedResult builds the skipped result for nodeType via the registry,
// reporting false when the type is unregistered.
func NewSkippedResult(nodeType spi.Kind, base spi.BaseExecutionResult) (spi.AnyResult, bool) {
	kind, ok := nodeKinds[nodeType]
	if !ok {
		return nil, false
	}
	return kind.newSkipped(base), true
}

// typedNode is a built-in node: a struct that embeds BaseNode.
type typedNode interface {
	AnyNode

	base() *BaseNode
}

// decodeNode fills node from its JSON, validates it when its kind has a
// Validate method and applies the run_when default.
func decodeNode(data []byte, node typedNode) (AnyNode, error) {
	if err := json.Unmarshal(data, node); err != nil {
		return nil, err
	}
	if checked, ok := node.(interface{ Validate() error }); ok {
		if err := checked.Validate(); err != nil {
			return nil, err
		}
	}
	base := node.base()
	if base.RunWhen == "" {
		base.RunWhen = spi.RunWhenOnSuccess
	}
	return node, nil
}

//nolint:gochecknoinits // register built-in node kinds at package load
func init() {
	registerCoreNodeKinds()
	registerFlowNodeKinds()
	registerWaitNodeKinds()
	registerContractNodeKinds()
	registerDatabaseNodeKinds()
	registerBashNodeKind()
	registerBrowserNodeKind()
	registerRunTestsNodeKind()
}

// registerCoreNodeKinds registers the original primitive node kinds.
func registerCoreNodeKinds() {
	RegisterNodeKind(spi.KindRequest,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &RequestNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &RequestExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindDelay,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &DelayNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &DelayExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindModule,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &ModuleNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &ModuleExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerFlowNodeKinds registers the flow-authoring node kinds.
func registerFlowNodeKinds() {
	RegisterNodeKind(spi.KindSetVariable,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &SetVariableNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &SetVariableExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindLoop,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &LoopNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &LoopExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindPoll,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &PollNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &PollExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindAssert,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &AssertNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &AssertExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindBranch,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &BranchNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &BranchExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindSse,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &SseNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &SseExecutionResult{BaseExecutionResult: base}
		},
	)
}

func registerContractNodeKinds() {
	RegisterNodeKind(spi.KindInput,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &InputNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &InputExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindOutput,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &OutputNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &OutputExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerWaitNodeKinds registers the nodes that wait for something to reach
// the run from outside: an HTTP request or an email.
func registerWaitNodeKinds() {
	RegisterNodeKind(spi.KindWebhookWait,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &WebhookWaitNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &WebhookWaitExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindEmailWait,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &EmailWaitNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &EmailWaitExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerDatabaseNodeKinds registers the nodes that write to a customer's
// private database from a self-hosted runner: PostgreSQL and Redis or Valkey.
func registerDatabaseNodeKinds() {
	RegisterNodeKind(spi.KindPostgres,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &PostgresNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &PostgresExecutionResult{BaseExecutionResult: base}
		},
	)
	RegisterNodeKind(spi.KindRedis,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &RedisNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &RedisExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerBashNodeKind registers the node that runs a shell command on a
// self-hosted runner whose operator enabled it.
func registerBashNodeKind() {
	RegisterNodeKind(spi.KindBash,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &BashNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &BashExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerBrowserNodeKind registers the node that drives Chromium on a
// self-hosted runner whose operator enabled it.
func registerBrowserNodeKind() {
	RegisterNodeKind(spi.KindBrowser,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &BrowserNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &BrowserExecutionResult{BaseExecutionResult: base}
		},
	)
}

// registerRunTestsNodeKind registers the node that runs test flows through
// Echopoint and waits for their verdict.
func registerRunTestsNodeKind() {
	RegisterNodeKind(spi.KindRunTests,
		func(data []byte) (AnyNode, error) { return decodeNode(data, &RunTestsNode{}) },
		func(base spi.BaseExecutionResult) spi.AnyResult {
			return &RunTestsExecutionResult{BaseExecutionResult: base}
		},
	)
}
