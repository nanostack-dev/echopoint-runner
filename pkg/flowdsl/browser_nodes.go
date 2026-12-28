package flowdsl

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nanostack-dev/saltimbanque/steps"
	"gopkg.in/yaml.v3"

	"github.com/nanostack-dev/echopoint-runner/pkg/flowdsl/wire"
)

// Limits of a browser node; the runner enforces the same.
const (
	maxBrowserSteps = 200
	// The runner keeps 8 pictures. One of them is for the failure.
	maxBrowserPictureSteps = 7
	maxBrowserFiles        = 10
	maxBrowserFileBytes    = 1 << 20
	maxBrowserTimeoutMs    = 600000
	maxBrowserViewport     = 4096
	// With the mocks of the steps.
	maxBrowserMocks = 50
	// What keep_downloads can say, without_secrets when it is absent.
	keepDownloadsKey = "keep_downloads"
	keepSessionKey   = "keep_session"
	sessionKey       = "session"
	encodingText     = "text"
	encodingBase64   = "base64"
)

// browserPermissions are those that the runner grants. The others give a page something of
// the runner's machine, such as its camera.
//
//nolint:gochecknoglobals // immutable lookup table
var browserPermissions = []string{
	"background-sync", "clipboard-read", "clipboard-write", "geolocation", "notifications", "payment-handler",
	"screen-wake-lock", "storage-access",
}

//nolint:gochecknoglobals // immutable lookup table
var keepDownloadsValues = []string{"without_secrets", "all", "none"}

// browserSpec is a browser node: steps in the format of saltimbanque, the files that its
// upload steps send, and which of the files that the pages download are kept.
type browserSpec struct {
	script        *steps.Script
	files         []browserFile
	keepDownloads string
	keepSession   bool
	session       string
}

type browserFile struct {
	name string
	wire.BrowserFile
}

func (f browserFile) isText() bool { return f.Encoding == nil || *f.Encoding != encodingBase64 }

// parseBrowser reads a browser node. The steps are read and checked by saltimbanque,
// the code that runs them, so the file cannot pass here and fail there.
func (g *graph) parseBrowser(node *dslNode, body *yaml.Node) {
	m, ok := g.kindMap(node, body)
	if !ok {
		return
	}
	spec := &browserSpec{}
	node.browser = spec
	if raw, exists := m.take("files"); exists {
		spec.files = g.browserFiles(node, raw)
	}
	if _, exists := m.val[keepDownloadsKey]; exists {
		line := m.keyLine(keepDownloadsKey)
		spec.keepDownloads = g.takeString(m, keepDownloadsKey)
		if !slices.Contains(keepDownloadsValues, spec.keepDownloads) {
			g.add(Error, line, "browser node %q: keep_downloads must be one of %s", node.id,
				strings.Join(keepDownloadsValues, ", "))
		}
	}
	g.browserSession(node, spec, m)
	for key, instead := range map[string]string{
		"name":   "write display on the node",
		"inputs": "the flow declares its inputs",
		// The runner has no other, so another value would be lost without a word.
		"browser": "the steps run in Chromium",
	} {
		if _, exists := m.take(key); exists {
			g.add(Error, m.keyLine(key), "browser node %q does not take %s: %s", node.id, key, instead)
		}
	}
	if _, exists := m.val["steps"]; !exists {
		g.add(Error, m.line, "node %q needs steps", node.id)
		return
	}
	script, err := steps.ParseNode(g.source, withoutKeys(
		body, "files", keepDownloadsKey, keepSessionKey, sessionKey, "name", "inputs", "browser",
	))
	if err != nil {
		var problems steps.Problems
		if !errors.As(err, &problems) {
			g.add(Error, m.line, "browser node %q: %s", node.id, err)
			return
		}
		for _, problem := range problems {
			g.add(Error, problem.Line, "browser node %q: %s", node.id, problem.Message)
		}
		return
	}
	spec.script = script
	g.checkBrowser(node, m)
}

// One reference and nothing else: a session signs somebody in, so it is never part of a file.
var browserSessionReference = regexp.MustCompile(`^\{\{\s*[^{}\n]+?\s*\}\}$`)

// browserSession reads the two settings that take a sign-in from one browser to another.
func (g *graph) browserSession(node *dslNode, spec *browserSpec, m ymap) {
	if keep := g.takeFlag(node, m, keepSessionKey); keep != nil {
		spec.keepSession = *keep
	}
	if _, exists := m.val[sessionKey]; !exists {
		return
	}
	line := m.keyLine(sessionKey)
	spec.session = g.takeString(m, sessionKey)
	// The message does not repeat it: it can be a real session.
	if !browserSessionReference.MatchString(spec.session) {
		g.add(Error, line, "browser node %q: session must be one reference to the session of a browser node with "+
			"keep_session: true, such as {{sign-in.session}}", node.id)
	}
}

// withoutKeys returns a copy of a mapping without some of its keys.
func withoutKeys(body *yaml.Node, keys ...string) *yaml.Node {
	out := *body
	out.Content = nil
	for i := 0; i+1 < len(body.Content); i += 2 {
		if !slices.Contains(keys, body.Content[i].Value) {
			out.Content = append(out.Content, body.Content[i], body.Content[i+1])
		}
	}
	return &out
}

func (g *graph) checkBrowser(node *dslNode, m ymap) {
	script := node.browser.script
	if len(script.Steps) > maxBrowserSteps {
		g.add(Error, m.keyLine("steps"), "browser node %q has %d steps, at most %d",
			node.id, len(script.Steps), maxBrowserSteps)
	}
	pictures := 0
	for i := range script.Steps {
		if script.Steps[i].Verb() == steps.Screenshot {
			pictures++
		}
	}
	if pictures > maxBrowserPictureSteps {
		g.add(Error, m.keyLine("steps"), "browser node %q has %d screenshot steps, at most %d",
			node.id, pictures, maxBrowserPictureSteps)
	}
	// The steps are valid here, so their size is the one reason not to write them back.
	if _, err := steps.Marshal(script); err != nil {
		g.add(Error, m.keyLine("steps"), "browser node %q: the steps are larger than 1 MiB", node.id)
	}
	if script.TimeoutMS > maxBrowserTimeoutMs {
		g.add(Error, m.keyLine("timeout_ms"), "node %q timeout_ms must not exceed %d", node.id, maxBrowserTimeoutMs)
	}
	if v := script.Viewport; v != nil && (v.Width > maxBrowserViewport || v.Height > maxBrowserViewport) {
		g.add(Error, m.keyLine("viewport"), "browser node %q viewport must not exceed %d pixels on a side",
			node.id, maxBrowserViewport)
	}
	g.checkBrowserSettings(node, m)
	used := map[string]bool{}
	for i, step := range script.Steps {
		for _, name := range step.Files {
			used[name] = true
			if !slices.ContainsFunc(node.browser.files, func(f browserFile) bool { return f.name == name }) {
				g.add(Error, m.keyLine("steps"), "browser node %q step %d uploads %q, which is not in files",
					node.id, i+1, name)
			}
		}
	}
	for _, file := range node.browser.files {
		if !used[file.name] {
			g.add(Warning, m.keyLine("files"), "browser node %q never uploads the file %q", node.id, file.name)
		}
	}
}

func (g *graph) checkBrowserSettings(node *dslNode, m ymap) {
	script := node.browser.script
	mocks := len(script.Mocks)
	for i := range script.Steps {
		if script.Steps[i].Mock != nil {
			mocks++
		}
	}
	if mocks > maxBrowserMocks {
		g.add(Error, m.keyLine("mocks"), "browser node %q has %d mocks, at most %d with those of the steps",
			node.id, mocks, maxBrowserMocks)
	}
	for _, name := range script.Permissions {
		if !slices.Contains(browserPermissions, name) {
			g.add(Error, m.keyLine("permissions"), "browser node %q: permission %q is not one of %s",
				node.id, name, strings.Join(browserPermissions, ", "))
		}
	}
	if slices.Contains(script.Permissions, "geolocation") && script.Geolocation == nil {
		g.add(Error, m.keyLine("permissions"), "browser node %q: the permission geolocation needs the position: "+
			"write geolocation with latitude and longitude, which also grants it", node.id)
	}
	if g.inline && script.Video != nil {
		g.add(Warning, m.keyLine("video"), "browser node %q records no video here: the result of a loop or a poll "+
			"has no place for it. Run the node at the top of the flow to see it", node.id)
	}
}

func (g *graph) browserFiles(node *dslNode, raw *yaml.Node) []browserFile {
	m, err := mappingOf(raw)
	if err != nil {
		g.add(Error, lineOf(raw), "browser node %q files must be a map of name: file", node.id)
		return nil
	}
	if len(m.order) > maxBrowserFiles {
		g.add(Error, lineOf(raw), "browser node %q must have at most %d files", node.id, maxBrowserFiles)
	}
	files := make([]browserFile, 0, len(m.order))
	for _, name := range m.order {
		fields, fieldsErr := mappingOf(m.val[name])
		if fieldsErr != nil {
			g.add(Error, m.lines[name], "browser node %q file %q: write filename and content", node.id, name)
			continue
		}
		files = append(files, g.browserFile(node, name, fields))
	}
	return files
}

func (g *graph) browserFile(node *dslNode, name string, m ymap) browserFile {
	file := browserFile{name: name}
	_, hasContent := m.val["content"]
	file.Filename = g.takeString(m, "filename")
	file.Content = g.takeString(m, "content")
	if value := g.takeString(m, "content_type"); value != "" {
		file.ContentType = &value
	}
	if value := g.takeString(m, "encoding"); value != "" {
		encoding := wire.BrowserFileEncoding(value)
		file.Encoding = &encoding
	}
	fail := func(key, why string) {
		g.add(Error, m.keyLine(key), "browser node %q file %q: %s", node.id, name, why)
	}
	if file.Filename == "" || strings.ContainsAny(file.Filename, "/\\\x00") {
		fail("filename", "needs a filename without a path")
	}
	if !hasContent {
		fail("content", "needs content")
	}
	if len(file.Content) > maxBrowserFileBytes {
		fail("content", "content is larger than 1 MiB")
	}
	switch {
	case file.Encoding == nil || *file.Encoding == encodingText:
	case *file.Encoding != encodingBase64:
		fail("encoding", "encoding must be text or base64")
	default:
		if _, err := base64.StdEncoding.DecodeString(file.Content); err != nil {
			fail("content", "content is not valid base64")
		}
	}
	g.rejectNodeFields(node.id, m)
	return file
}

// browserTexts are the templates of a browser node that name inputs of the flow.
// {{steps.name}} is a value that the script itself reads.
func browserTexts(n *dslNode) []string {
	if n.browser == nil {
		return nil
	}
	var texts []string
	if n.browser.script != nil {
		for _, name := range n.browser.script.References() {
			texts = append(texts, "{{"+name+"}}")
		}
	}
	if n.browser.session != "" {
		texts = append(texts, n.browser.session)
	}
	for _, file := range n.browser.files {
		if file.isText() {
			texts = append(texts, file.Content)
		}
	}
	return texts
}

// checkBrowserExpects refuses a status check: a browser step has no status.
func (g *graph) checkBrowserExpects(node *dslNode, line int) {
	if node.browser == nil {
		return
	}
	for i, check := range node.expects {
		if check.ExtractorType == wire.ExtractorTypeStatusCode {
			g.add(Error, line, "browser node %q: assert #%d: a browser step has no status; "+
				"use an expect step, or assert on $.values, $.title or $.final_url", node.id, i+1)
		}
	}
}

func lowerBrowser(n *dslNode) (wire.FlowNode, error) {
	var node wire.FlowNode
	// The keys of a script have the names and shapes of the stored fields. One that the
	// contract does not have is an error, not a loss.
	encoded, err := json.Marshal(n.browser.script)
	if err != nil {
		return node, err
	}
	var data wire.BrowserNodeData
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber() // the answer of a mock keeps its digits
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&data); err != nil {
		return node, err
	}
	if len(n.browser.files) > 0 {
		files := make(map[string]wire.BrowserFile, len(n.browser.files))
		for _, file := range n.browser.files {
			files[file.name] = file.BrowserFile
		}
		data.Files = &files
	}
	if n.browser.keepDownloads != "" {
		data.KeepDownloads = &n.browser.keepDownloads
	}
	if n.browser.keepSession {
		data.KeepSession = &n.browser.keepSession
	}
	if n.browser.session != "" {
		data.Session = &n.browser.session
	}
	err = node.FromBrowserFlowNode(wire.BrowserFlowNode{
		Id:          n.id,
		Type:        wire.BrowserFlowNodeTypeBrowser,
		DisplayName: n.display,
		RunWhen:     runWhenOf(n.runWhen),
		Assertions:  baseAssertions(n),
		Outputs:     extractorOutputs(n.outputs),
		Data:        data,
	})
	return node, err
}

// addBrowser writes the steps with saltimbanque, in its canonical short forms.
func addBrowser(body *mapBuilder, node wire.FlowNode) error {
	stored, err := node.AsBrowserFlowNode()
	if err != nil {
		return err
	}
	// The other stored fields have the names and shapes of a script.
	files, keep := stored.Data.Files, stored.Data.KeepDownloads
	keepSession, session := stored.Data.KeepSession, stored.Data.Session
	stored.Data.Files, stored.Data.KeepDownloads = nil, nil
	stored.Data.KeepSession, stored.Data.Session = nil, nil
	encoded, err := json.Marshal(stored.Data)
	if err != nil {
		return err
	}
	var script steps.Script
	if err = json.Unmarshal(encoded, &script); err != nil {
		return err
	}
	text, err := steps.Marshal(&script)
	if err != nil {
		return err
	}
	var document yaml.Node
	if err = yaml.Unmarshal(text, &document); err != nil {
		return err
	}
	spec := &mapBuilder{node: document.Content[0]}
	if keep != nil && *keep != "" {
		spec.str(keepDownloadsKey, *keep)
	}
	if session != nil && *session != "" {
		spec.str(sessionKey, *session)
	}
	if keepSession != nil && *keepSession {
		spec.bool(keepSessionKey, true)
	}
	if files != nil && len(*files) > 0 {
		spec.raw("files", browserFilesNode(*files))
	}
	body.raw(kindBrowser, spec.node)
	return nil
}

func browserFilesNode(files map[string]wire.BrowserFile) *yaml.Node {
	out := newMap()
	for _, name := range slices.Sorted(maps.Keys(files)) {
		file := newMap()
		file.str("filename", files[name].Filename)
		if files[name].ContentType != nil {
			file.str("content_type", *files[name].ContentType)
		}
		if files[name].Encoding != nil {
			file.str("encoding", string(*files[name].Encoding))
		}
		file.str("content", files[name].Content)
		out.raw(name, file.node)
	}
	return out.node
}

// browserOutputs are the outputs every browser node publishes for references.
var browserOutputs = []string{"values", "final_url", "title", "duration_ms"}

// outputs are those that this node publishes. A nil spec is a node with a mistake.
func (s *browserSpec) outputs() []string {
	if s == nil || !s.keepSession {
		return browserOutputs
	}
	return append(slices.Clone(browserOutputs), sessionKey)
}
