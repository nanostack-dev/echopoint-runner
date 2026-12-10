package flowdsl

import (
	"strings"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/sqltemplate"
	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"

	"gopkg.in/yaml.v3"
)

// databaseFilled are the fields launch fills from the database connection.
const urlKey = "url"

var databaseFilled = []string{urlKey, "writes_allowed"}

// parseDatabase reads a postgres or redis node. The package id is the
// connection's database package; launch fills the URL and whether writes are
// allowed from the connection.
func (g *graph) parseDatabase(node *dslNode, body *yaml.Node) {
	m, ok := g.kindMap(node, body)
	if !ok {
		return
	}
	for _, key := range databaseFilled {
		if _, set := m.val[key]; set {
			g.add(Error, m.keyLine(key),
				"%s node %q: remove url and writes_allowed: launch fills them from the database connection",
				node.kind, node.id)
			break
		}
	}
	for _, key := range databaseFilled {
		delete(m.val, key)
	}
	textKey, argsKey, fallback := "statement", "params", defaultPostgresDatabase
	if node.kind == kindRedis {
		textKey, argsKey, fallback = "command", "args", defaultRedisDatabase
	}
	spec := &dbSpec{database: fallback}
	if _, set := m.val["database"]; set {
		line := m.keyLine("database")
		spec.database = strings.TrimSpace(g.takeString(m, "database"))
		if spec.database == "" {
			g.add(Error, line, "%s node %q: database must name the database package, such as %s",
				node.kind, node.id, fallback)
		}
	}
	textLine := m.keyLine(textKey)
	spec.text = requireString(g, node, m, textKey)
	if raw, exists := m.take(argsKey); exists {
		spec.args = g.databaseArgs(node, argsKey, raw)
	}
	switch {
	case node.kind == kindRedis && strings.Contains(spec.text, "{{"):
		g.add(Error, textLine,
			"redis node %q: command must not contain {{ }}: pass values in args and use the command alone",
			node.id)
	case node.kind == kindPostgres && sqltemplate.HasTemplates(spec.text):
		// The statement is stored as written; Echopoint lowers it to $n and params
		// at launch. Lowering here only checks that it can.
		if _, _, err := sqltemplate.Lower(spec.text, spec.args); err != nil {
			g.add(Error, textLine, "postgres node %q: statement: %s", node.id, err.Error())
		}
	}
	spec.timeout = g.takePositive(node, m, "timeout_ms")
	if spec.timeout != nil && *spec.timeout > maxDatabaseTimeoutMs {
		g.add(Error, m.keyLine("timeout_ms"), "node %q timeout_ms must not exceed %d", node.id, maxDatabaseTimeoutMs)
	}
	g.rejectNodeFields(node.id, m)
	node.db = spec
}

func (g *graph) databaseArgs(node *dslNode, key string, raw *yaml.Node) []any {
	if raw.Kind != yaml.SequenceNode {
		g.add(Error, lineOf(raw), "node %q %s must be a list", node.id, key)
		return nil
	}
	out := make([]any, 0, len(raw.Content))
	for _, item := range raw.Content {
		value, err := decodeAny(item)
		if err != nil {
			g.add(Error, lineOf(item), "node %q %s: %s", node.id, key, err.Error())
			continue
		}
		out = append(out, value)
	}
	return out
}

// checkDatabaseExpects refuses a status check: a statement has a result body
// and no status code.
func (g *graph) checkDatabaseExpects(node *dslNode, line int) {
	if node.db == nil {
		return
	}
	for i, check := range node.expects {
		if check.ExtractorType == wire.ExtractorTypeStatusCode {
			g.add(Error, line, "%s node %q: assert #%d: a database step has no status; assert on its result path",
				node.kind, node.id, i+1)
		}
	}
}

func dbRef(spec *dbSpec) wire.IntegrationNodeRef {
	return wire.IntegrationNodeRef{Id: spec.database}
}

func anySlicePtr(items []any) *[]any {
	if len(items) == 0 {
		return nil
	}
	return &items
}

func lowerPostgres(n *dslNode) (wire.FlowNode, error) {
	var node wire.FlowNode
	err := node.FromPostgresFlowNode(wire.PostgresFlowNode{
		Id:          n.id,
		Type:        wire.PostgresFlowNodeTypePostgres,
		DisplayName: n.display,
		RunWhen:     runWhenOf(n.runWhen),
		Assertions:  baseAssertions(n),
		Outputs:     extractorOutputs(n.outputs),
		Data: wire.PostgresNodeData{
			Integration: dbRef(n.db),
			Statement:   n.db.text,
			Params:      anySlicePtr(n.db.args),
			TimeoutMs:   n.db.timeout,
		},
	})
	return node, err
}

func lowerRedis(n *dslNode) (wire.FlowNode, error) {
	var node wire.FlowNode
	err := node.FromRedisFlowNode(wire.RedisFlowNode{
		Id:          n.id,
		Type:        wire.RedisFlowNodeTypeRedis,
		DisplayName: n.display,
		RunWhen:     runWhenOf(n.runWhen),
		Assertions:  baseAssertions(n),
		Outputs:     extractorOutputs(n.outputs),
		Data: wire.RedisNodeData{
			Integration: dbRef(n.db),
			Command:     n.db.text,
			Args:        anySlicePtr(n.db.args),
			TimeoutMs:   n.db.timeout,
		},
	})
	return node, err
}

// databaseBody renders a database node's body. The default package id is left
// out of the file.
func databaseBody(kind, text, textKey, argsKey, id string, args *[]any, timeout *int) (*mapBuilder, error) {
	spec := newMap()
	fallback := defaultPostgresDatabase
	if kind == kindRedis {
		fallback = defaultRedisDatabase
	}
	if id != fallback {
		spec.str("database", id)
	}
	spec.str(textKey, text)
	if args != nil && len(*args) > 0 {
		rendered, err := valueNode(*args)
		if err != nil {
			return nil, err
		}
		spec.raw(argsKey, rendered)
	}
	addInt(spec, "timeout_ms", timeout)
	return spec, nil
}

func addPostgres(body *mapBuilder, node wire.FlowNode) error {
	data, err := node.AsPostgresFlowNode()
	if err != nil {
		return err
	}
	spec, err := databaseBody(kindPostgres, data.Data.Statement, "statement", "params",
		data.Data.Integration.Id, data.Data.Params, data.Data.TimeoutMs)
	if err != nil {
		return err
	}
	body.raw(kindPostgres, spec.node)
	return nil
}

func addRedis(body *mapBuilder, node wire.FlowNode) error {
	data, err := node.AsRedisFlowNode()
	if err != nil {
		return err
	}
	spec, err := databaseBody(kindRedis, data.Data.Command, "command", "args",
		data.Data.Integration.Id, data.Data.Args, data.Data.TimeoutMs)
	if err != nil {
		return err
	}
	body.raw(kindRedis, spec.node)
	return nil
}
