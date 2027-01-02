package flowdsl

import (
	"fmt"
	"strconv"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"
)

// Severity is how serious a diagnostic is. A warning still compiles.
type Severity int

const (
	// Error means the file does not compile.
	Error Severity = iota
	// Warning means the file compiles, with something the author should see.
	Warning
)

// Diagnostic is one problem found while reading or checking a flow file.
type Diagnostic struct {
	File     string   `json:"file,omitempty"`
	Line     int      `json:"line,omitempty"`
	Severity Severity `json:"-"`
	Message  string   `json:"message"`
}

func (d Diagnostic) String() string {
	where := d.File
	if d.Line > 0 && where != "" {
		where = where + ":" + strconv.Itoa(d.Line)
	}
	msg := d.Message
	if where != "" {
		msg = where + ": " + msg
	}
	if d.Severity == Warning {
		return "warning: " + msg
	}
	return msg
}

// Flow is one compiled create-flow document.
type Flow struct {
	// Path is the file's module path, such as anchor/login.
	Path    string                 `json:"path"`
	Request wire.CreateFlowRequest `json:"request"`
}

// Outcome is everything a compile found. Flows with an error are omitted.
type Outcome struct {
	Flows       []Flow
	Diagnostics []Diagnostic
}

// Errors returns the diagnostics that failed the compile.
func (o Outcome) Errors() []Diagnostic {
	return o.filter(Error)
}

// Warnings returns the diagnostics that did not fail the compile.
func (o Outcome) Warnings() []Diagnostic {
	return o.filter(Warning)
}

func (o Outcome) filter(sev Severity) []Diagnostic {
	var out []Diagnostic
	for _, d := range o.Diagnostics {
		if d.Severity == sev {
			out = append(out, d)
		}
	}
	return out
}

func (o Outcome) filterPaths(keep map[string]bool) Outcome {
	var next Outcome
	for _, flow := range o.Flows {
		if keep[flow.Path] {
			next.Flows = append(next.Flows, flow)
		}
	}
	for _, d := range o.Diagnostics {
		if d.File == "" || keep[d.File] {
			next.Diagnostics = append(next.Diagnostics, d)
		}
	}
	return next
}

const defaultFlowVersion = "1.0"

// bodyEncodingKey is the request field that sends a body form-encoded.
const bodyEncodingKey = "body_encoding"

// followRedirectsKey is the request field that decides whether redirects are followed.
const followRedirectsKey = "follow_redirects"

// statusWord is the YAML spelling of a status_code extractor, both as an
// expect target (`status between 200 299`) and as an output (`status: status`).
const (
	statusWord = "status"
	htmlWord   = "html"
	regexWord  = "regex"

	// maxEmailWaitTimeoutMs is the lifetime of a run inbox address.
	maxEmailWaitTimeoutMs = 120 * 60 * 1000
)

const (
	kindRequest = "request"
	kindModule  = "module"
	kindDelay   = "delay"
	kindSet     = "set_variable"
	kindAssert  = "assert"
	kindBranch  = "branch"
	kindPoll    = "poll"
	kindLoop    = "loop"
	kindWebhook = "webhook_wait"
	kindEmail   = "email_wait"
	kindSSE     = "sse"
	kindInput   = "input"
	kindOutput  = "output"

	// kindPostgres and kindRedis are database steps: one statement or command on
	// the customer's database. Launch fills the connection from the database package.
	kindPostgres = "postgres"
	kindRedis    = "redis"

	// kindBash runs one shell command on a self-hosted runner whose operator
	// enabled it.
	kindBash = "bash"

	// kindBrowser runs steps in Chromium on a self-hosted runner whose operator
	// enabled it.
	kindBrowser = "browser"

	// kindRunTests runs test flows through Echopoint and waits for their verdict.
	kindRunTests = "run_tests"

	// kindIntegration is a request or webhook_wait node that an integration fills at launch.
	kindIntegration = "integration"
)

// kindKey is the YAML key an author writes. set is the file's spelling of a
// set_variable node.
var kindKeys = []string{
	"request", kindModule, "delay", "set", "assert", "branch", "poll", "loop", "webhook_wait", kindEmail,
	"sse", kindIntegration, kindPostgres, kindRedis, kindBash, kindBrowser, kindRunTests,
	kindInput, kindOutput,
}

func canonicalKind(key string) string {
	if key == "set" {
		return kindSet
	}
	return key
}

type graph struct {
	path        string
	source      []byte // the whole file, for the reader of browser steps
	inline      bool
	line        int
	name        string
	description string
	role        string
	version     string
	tags        []string
	id          string
	folder      string
	folderLine  int
	inputs      []string
	public      []string
	nodes       []*dslNode
	fromSteps   bool
	exports     map[string]string
	injected    []string // loop item and index names visible inside a body
	diags       []Diagnostic

	// descriptionSet and tagsSet record that the file wrote the key, even
	// empty: an explicit `description: ""` or `tags: []` lowers to a clear,
	// and an absent key lowers to nothing.
	descriptionSet bool
	tagsSet        bool
}

func (g *graph) add(sev Severity, line int, format string, args ...any) {
	g.diags = append(g.diags, Diagnostic{
		File:     g.path,
		Line:     line,
		Severity: sev,
		Message:  fmt.Sprintf(format, args...),
	})
}

func (g *graph) collect() []Diagnostic {
	out := append([]Diagnostic{}, g.diags...)
	for _, n := range g.nodes {
		out = append(out, nestedDiags(n)...)
	}
	return out
}

func nestedDiags(n *dslNode) []Diagnostic {
	var out []Diagnostic
	if n.poll != nil && n.poll.body != nil {
		out = append(out, n.poll.body.collect()...)
	}
	if n.loop != nil && n.loop.body != nil {
		out = append(out, n.loop.body.collect()...)
	}
	return out
}

func (g *graph) hasError() bool {
	for _, d := range g.collect() {
		if d.Severity == Error {
			return true
		}
	}
	return false
}

type dslNode struct {
	id       string
	line     int
	display  string
	runWhen  string
	next     []string
	nextSet  bool
	fail     []string
	kind     string
	outputs  []outDecl
	expects  []wire.CompositeAssertion
	request  *reqSpec
	module   *modSpec
	delayMS  int
	vars     []pair
	assert   *assertSpec
	branch   *branchSpec
	poll     *pollSpec
	loop     *loopSpec
	hook     *hookSpec
	mail     *mailSpec
	sse      *sseSpec
	integ    *integSpec
	db       *dbSpec
	bash     *bashSpec
	browser  *browserSpec
	runTests *runTestsSpec
	input    *inputSpec
	output   *outputSpec
}

type outDecl struct {
	name      string
	binding   string
	extractor string
	path      string
	header    string
	selector  string
	attribute string
	all       bool
	pattern   string
	group     *int
	secret    bool
	line      int
}

type pair struct {
	key string
	val any
}

type reqSpec struct {
	method  string
	url     string
	headers []pair
	query   []pair
	body    any
	hasBody bool
	// encoding is the body_encoding value: "" or form.
	encoding string
	timeout  *int
	// follow is the follow_redirects value: nil when the file has none.
	follow *bool
}

// integSpec is an integration node: an operation call or an event wait.
type integSpec struct {
	id        string
	operation string
	event     string
	inputs    []pair
	timeout   *int
	settle    *int
	// follow is the follow_redirects value of an operation.
	follow *bool
	groups []hookGroup
}

func (s *integSpec) isEvent() bool { return s.event != "" }

// dbSpec is a postgres or redis node. text is the statement or the command, and
// args are the params or the args.
type dbSpec struct {
	// database is the database package id: integration.id on the wire.
	database string
	text     string
	args     []any
	timeout  *int
}

// maxDatabaseTimeoutMs is the longest a database step may run.
const maxDatabaseTimeoutMs = 60000

// defaultPostgresDatabase and defaultRedisDatabase are the database packages a
// file that names none uses.
const (
	defaultPostgresDatabase = "postgres"
	defaultRedisDatabase    = "redis"
)

type modSpec struct {
	ref      string
	refLine  int
	flowID   string
	inputs   []pair
	explicit bool
}

type assertSpec struct {
	target any
	set    bool
}

type branchCase struct {
	when   wire.CompositeAssertion
	target string
}

type branchSpec struct {
	target        any
	targetSet     bool
	cases         []branchCase
	defaultTarget string
	hasDefault    bool
}

type pollSpec struct {
	maxAttempts *int
	interval    *int
	timeout     *int
	body        *graph
}

type loopSpec struct {
	items      any
	itemVar    string
	indexVar   string
	max        *int
	continueOn *bool
	body       *graph
}

type hookGroup struct {
	name   string
	min    *int
	max    *int
	checks []wire.CompositeAssertion
}

type hookSpec struct {
	timeout *int
	settle  *int
	groups  []hookGroup
}

// mailSpec is an email wait: a webhook wait's timing and expected events,
// plus the patterns that pick its links and its code.
type mailSpec struct {
	hookSpec

	linkPattern string
	codePattern string
}

type sseSpec struct {
	url        string
	method     string
	headers    []pair
	timeout    *int
	maxEvents  *int
	completion *string
	stop       *bool
	allowNone  *bool
	follow     *bool
}

type inputPropSpec struct {
	name        string
	schemaType  string
	format      string
	description string
	enum        []any
	hasDefault  bool
	defaultVal  any
	required    bool
	secret      bool
}

type inputSpec struct {
	properties []inputPropSpec
	required   []string
}

type outputPropSpec struct {
	name        string
	schemaType  string
	format      string
	description string
	enum        []any
	value       any
	secret      bool
}

type outputSpec struct {
	properties []outputPropSpec
}
