// Package redact masks the values of secret flow inputs and secret node outputs
// in everything the runner reports back — node results, the flow result, and
// progress events.
// It is applied once, at the boundary where results leave the runner, so the
// engine keeps working with the real values while a flow runs.
package redact

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Mask is what a secret value is replaced with.
const Mask = "***"

// responseBodyField names the one reported field carrying base64-encoded bytes
// (node.RequestExecutionResult.ResponseBody). A server echoing a secret there
// is invisible to a plaintext scan, and base64 has no offset-stable encoding to
// search for, so the field is decoded, masked, and re-encoded.
const responseBodyField = "response_body"

// MinLearnedLength is the fewest characters a secret output value needs to be
// masked by value. Shorter text, such as true, 1 or a status word, occurs
// everywhere in a run's reports, so masking it by value would wipe them out
// while protecting nothing a guess could not recover.
const MinLearnedLength = 6

// MaxLearnedValues caps the distinct secret output values one run masks by
// value. Each one is matched against every string the run reports.
const MaxLearnedValues = 500

// Redactor masks a set of secret values. A nil or zero Redactor is a valid
// no-op. LearnOutput grows the set while a run executes, so a value a node
// extracts into a secret output is masked in everything reported after it.
type Redactor struct {
	mu      sync.RWMutex
	current *secretSet
	// known holds every value in current.secrets, for constant-time
	// de-duplication; learned counts the ones LearnOutput added.
	known   map[string]struct{}
	learned int
	// watchers receive the values masked by value, see Watch.
	watchers []*func(secrets ...string)

	// masked caches node results already masked, by original result.
	cacheMu sync.Mutex
	masked  map[spi.AnyResult]maskedEntry
}

// secretSet is an immutable snapshot of the values a Redactor masks. Each
// public call masks against one snapshot, so a value learned concurrently never
// leaves a single report half masked.
type secretSet struct {
	secrets []string
	// bodyForms is secrets plus, for each, the forms HTML, a URL and a JSON
	// encoder write it in. A response body is text the target server produced,
	// and a request URL is text Go escaped, so a secret there may have no
	// literal form.
	bodyForms []string
	// learned holds the secret output values masked by value, to match a JSON
	// number leaf, which has no text to scan, by its whole literal.
	learned map[string]struct{}
	// withheld holds the references ("node.output") of secret outputs that are
	// masked by name, because a value of theirs is too short or past the cap.
	withheld map[string]struct{}
	// sealed holds the IDs of the nodes that produced a withheld value. Their
	// reports keep only the fields that cannot carry it.
	sealed map[string]struct{}
}

// Source identifies secret-bearing values by key. Callers may provide one
// source for root inputs and additional sources for referenced-flow overrides.
type Source struct {
	Inputs     map[string]any
	SecretKeys []string
}

// New returns a Redactor for the values of the inputs named by secretKeys, or
// nil when none of them holds a non-empty value.
func New(inputs map[string]any, secretKeys []string) *Redactor {
	return NewFromSources(Source{Inputs: inputs, SecretKeys: secretKeys})
}

// NewFromSources returns one Redactor for secret values drawn from multiple
// independent input maps. Duplicate values are kept only once.
func NewFromSources(sources ...Source) *Redactor {
	var secrets []string
	known := make(map[string]struct{})
	for _, source := range sources {
		for _, key := range source.SecretKeys {
			for _, text := range inputTexts(source.Inputs[key]) {
				if _, seen := known[text]; text == "" || seen {
					continue
				}
				known[text] = struct{}{}
				secrets = append(secrets, text)
			}
		}
	}
	if len(secrets) == 0 {
		return nil
	}
	return &Redactor{current: newSecretSet(secrets, nil, nil, nil), known: known}
}

// newSecretSet orders secrets longest first: a secret that contains a shorter
// one is masked whole, instead of being left as a recognizable fragment around
// the shorter mask.
func newSecretSet(secrets []string, learned, withheld, sealed map[string]struct{}) *secretSet {
	slices.SortFunc(secrets, longestFirst)
	return &secretSet{
		secrets: secrets, bodyForms: bodyForms(secrets),
		learned: learned, withheld: withheld, sealed: sealed,
	}
}

// LearnOutput makes the value of output name of node nodeID secret. Each leaf
// of a map or slice counts on its own. A leaf of at least MinLearnedLength
// characters is masked by value from now on, up to MaxLearnedValues per run.
// Any other leaf withholds the output instead: it is masked by name wherever
// the run reports it, and its node's report drops the fields that could carry
// it. Empty text is ignored, as is a value already masked.
func (r *Redactor) LearnOutput(nodeID, name string, value any) {
	leaves := leafTexts(value, nil)
	if r == nil || len(leaves) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil {
		r.known = make(map[string]struct{})
	}
	var fresh []string
	withhold := false
	for _, text := range leaves {
		if _, seen := r.known[text]; seen {
			continue
		}
		if utf8.RuneCountInString(text) < MinLearnedLength || r.learned+len(fresh) >= MaxLearnedValues {
			withhold = true
			continue
		}
		r.known[text] = struct{}{}
		fresh = append(fresh, text)
	}
	if len(fresh) == 0 && !withhold {
		return
	}
	r.learned += len(fresh)
	r.learn(fresh, withhold, nodeID, name)
}

// learn adds values that r.known already has. r.mu is held.
func (r *Redactor) learn(fresh []string, withhold bool, nodeID, name string) {
	r.current = r.current.with(fresh, withhold, nodeID, name)
	for _, watcher := range r.watchers {
		(*watcher)(fresh...)
	}
}

// LearnSecret masks texts by value from now on, whatever their length, as the values of
// secret inputs are. It is for what a node uses as a password although the flow does not
// say that it is one.
func (r *Redactor) LearnSecret(texts ...string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.known == nil {
		r.known = make(map[string]struct{})
	}
	var fresh []string
	for _, text := range texts {
		if _, seen := r.known[text]; text == "" || seen {
			continue
		}
		r.known[text] = struct{}{}
		fresh = append(fresh, text)
	}
	if len(fresh) > 0 {
		r.learn(fresh, false, "", "")
	}
}

// Watch gives add every value that is masked by value: the known ones now, and each
// other one before LearnOutput returns. It ends when the caller calls the function that
// it returns. add must not call the Redactor.
func (r *Redactor) Watch(add func(secrets ...string)) func() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.current != nil {
		add(slices.Clone(r.current.secrets)...)
	}
	r.watchers = append(r.watchers, &add)
	return func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.watchers = slices.DeleteFunc(r.watchers, func(w *func(...string)) bool { return w == &add })
	}
}

// Withhold masks output name of node nodeID by name, without dropping any of
// the node's report: a module output bound to a withheld child output.
func (r *Redactor) Withhold(nodeID, name string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.current = r.current.withWithheld(outputRef(nodeID, name))
}

// Withheld reports whether a reference such as "mint.pin", or a path into one
// such as "mint.pin.0", names an output masked by name.
func (r *Redactor) Withheld(ref string) bool {
	set := r.load()
	return set != nil && set.refersToWithheld(ref)
}

// Seal reduces the report of node nodeID as if it had produced a withheld value:
// a node that shows a value it only used, or that ended before anybody knew the
// value of its secret output.
func (r *Redactor) Seal(nodeID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	sealed := secretSet{}
	if r.current != nil {
		sealed = *r.current
	}
	sealed.sealed = addKey(maps.Clone(sealed.sealed), nodeID)
	r.current = &sealed
}

// Sealed reports whether the report of node nodeID is reduced. See Seal.
func (r *Redactor) Sealed(nodeID string) bool {
	set := r.load()
	if set == nil {
		return false
	}
	_, sealed := set.sealed[nodeID]
	return sealed
}

// with returns a new snapshot adding fresh to the masked values and, when
// withhold is set, the output to the withheld ones and its node to the sealed.
func (set *secretSet) with(fresh []string, withhold bool, nodeID, name string) *secretSet {
	var secrets []string
	var learned, withheld, sealed map[string]struct{}
	if set != nil {
		secrets = slices.Clone(set.secrets)
		learned = maps.Clone(set.learned)
		withheld = maps.Clone(set.withheld)
		sealed = maps.Clone(set.sealed)
	}
	secrets = append(secrets, fresh...)
	for _, text := range fresh {
		learned = addKey(learned, text)
	}
	if withhold {
		withheld = addKey(withheld, outputRef(nodeID, name))
		sealed = addKey(sealed, nodeID)
	}
	return newSecretSet(secrets, learned, withheld, sealed)
}

func (set *secretSet) withWithheld(ref string) *secretSet {
	if set == nil {
		return newSecretSet(nil, nil, addKey(nil, ref), nil)
	}
	return &secretSet{
		secrets:   set.secrets,
		bodyForms: set.bodyForms,
		learned:   set.learned,
		withheld:  addKey(maps.Clone(set.withheld), ref),
		sealed:    set.sealed,
	}
}

func addKey(set map[string]struct{}, key string) map[string]struct{} {
	if set == nil {
		set = make(map[string]struct{})
	}
	set[key] = struct{}{}
	return set
}

func outputRef(nodeID, name string) string { return nodeID + "." + name }

// inputTexts lists the texts a secret input appears as in a report. A template
// writes a number as JSON does, and an object or array as its JSON text. The
// JSON text and each leaf of an object or array count when they are long enough
// not to mask common text, such as {}, all over the run.
func inputTexts(value any) []string {
	written := fmt.Sprintf("%v", value)
	tree, err := jsonTree(value)
	if err != nil {
		return []string{written}
	}
	switch tree.(type) {
	case nil:
		return nil
	case map[string]any, []any:
	default:
		return append(leafTexts(tree, nil), written)
	}
	parts := containerTexts(tree, append(leafTexts(tree, nil), written))
	var texts []string
	for _, part := range parts {
		if utf8.RuneCountInString(part) >= MinLearnedLength {
			texts = append(texts, part)
		}
	}
	return texts
}

// containerTexts adds the JSON text of value and of every object and array in
// it, since a template can write any of them. Templates leave <, > and & as they
// are, while other encoders escape them, so both forms count.
func containerTexts(value any, into []string) []string {
	switch typed := value.(type) {
	case map[string]any:
		for _, item := range typed {
			into = containerTexts(item, into)
		}
	case []any:
		for _, item := range typed {
			into = containerTexts(item, into)
		}
	default:
		return into
	}
	if escaped, err := json.Marshal(value); err == nil {
		into = append(into, string(escaped))
	}
	var literal bytes.Buffer
	encoder := json.NewEncoder(&literal)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err == nil {
		into = append(into, strings.TrimSuffix(literal.String(), "\n"))
	}
	return into
}

func leafTexts(value any, into []string) []string {
	switch typed := value.(type) {
	case nil:
		return into
	case map[string]any:
		for _, item := range typed {
			into = leafTexts(item, into)
		}
		return into
	case []any:
		for _, item := range typed {
			into = leafTexts(item, into)
		}
		return into
	}
	if text := leafText(value); text != "" {
		into = append(into, text)
	}
	// A template never uses an exponent, as JSON does for a very small or very
	// large number.
	if number, isNumber := value.(json.Number); isNumber {
		if parsed, err := number.Float64(); err == nil {
			into = append(into, strconv.FormatFloat(parsed, 'f', -1, 64))
		}
	}
	return into
}

// leafText writes a number or bool as JSON does, the form reports carry it in:
// fmt writes a float64 of seven or more digits in exponent form.
func leafText(value any) string {
	switch value.(type) {
	case bool, float32, float64, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, json.Number:
		if encoded, err := json.Marshal(value); err == nil {
			return string(encoded)
		}
	}
	return fmt.Sprintf("%v", value)
}

func (r *Redactor) load() *secretSet {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.current
}

func longestFirst(a, b string) int { return len(b) - len(a) }

// bodyForms lists every literal form a secret can take inside reported text:
//   - the value itself;
//   - the form HTML source writes it in: the html of an email keeps a link as
//     href="…&amp;…";
//   - the forms a URL writes it in (urlForms): a request node percent-encodes its
//     query_params into request_url, and Go escapes the URL it repeats in a
//     transport error;
//   - the value on one line, as a page shows a key file, and as saltimbanque writes
//     the text of a page error;
//   - each of these as a JSON encoder writes it: json.Marshal escapes &, < and >
//     as \u00XX, an encoder with SetEscapeHTML(false) leaves them alone, and
//     both escape " and \.
func bodyForms(secrets []string) []string {
	forms := make([]string, 0, len(secrets))
	seen := make(map[string]struct{}, len(secrets))
	for _, secret := range secrets {
		literals := append([]string{secret, html.EscapeString(secret)}, urlForms(secret)...)
		// Two letters between line breaks would mask every word that has them.
		if line := strings.Join(strings.Fields(secret), " "); utf8.RuneCountInString(line) >= MinLearnedLength {
			literals = append(literals, line)
		}
		for _, literal := range literals {
			for _, form := range []string{literal, jsonEscape(literal, true), jsonEscape(literal, false)} {
				if _, dup := seen[form]; !dup {
					seen[form] = struct{}{}
					forms = append(forms, form)
				}
			}
		}
	}
	slices.SortFunc(forms, longestFirst)
	return forms
}

// urlForms lists how Go writes secret inside a URL: url.Values.Encode writes a
// query value with a space as "+", other encoders write "%20", url.PathEscape
// escapes a path segment, '/' included, and url.URL.String escapes a whole
// path, keeping '/'. A secret with no character to escape yields itself.
func urlForms(secret string) []string {
	query := url.QueryEscape(secret)
	return []string{
		query,
		strings.ReplaceAll(query, "+", "%20"),
		url.PathEscape(secret),
		(&url.URL{Path: secret}).EscapedPath(),
	}
}

// jsonEscape returns how a JSON encoder writes s, without the quotes.
func jsonEscape(s string, escapeHTML bool) string {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(escapeHTML)
	if err := encoder.Encode(s); err != nil {
		return s
	}
	// Encode writes a quoted string followed by a newline.
	quoted := strings.TrimSuffix(buffer.String(), "\n")
	return strings.TrimSuffix(strings.TrimPrefix(quoted, `"`), `"`)
}

// Text masks every secret occurrence in s.
func (r *Redactor) Text(s string) string {
	return r.load().text(s)
}

// safeCut moves a cut at n back to the start of every secret form that
// straddles it, until none does.
func (set *secretSet) safeCut(s string, n int) int {
	if set == nil {
		return n
	}
	for moved := true; moved; {
		moved = false
		for _, form := range set.bodyForms {
			lo := max(0, n-len(form)+1)
			hi := min(len(s), n+len(form)-1)
			for offset := 0; lo+offset < hi; {
				found := strings.Index(s[lo+offset:hi], form)
				if found < 0 {
					break
				}
				start := lo + offset + found
				if start < n && start+len(form) > n {
					n = start
					moved = true
					break
				}
				offset += found + 1
			}
		}
	}
	return n
}

// minCutLength is the fewest characters of a secret that hideCut looks for.
// Fewer tell nothing, and would match in any text.
const minCutLength = 3

// hideCut masks each start of a secret form that ends at an Ellipsis.
func (set *secretSet) hideCut(s string) string {
	if set == nil {
		return s
	}
	for _, form := range set.bodyForms {
		if len(form) <= minCutLength {
			continue
		}
		for from := 0; ; {
			found := strings.Index(s[from:], form[:minCutLength])
			if found < 0 {
				break
			}
			start := from + found
			end := start + minCutLength
			for end < len(s) && end-start < len(form) && s[end] == form[end-start] {
				end++
			}
			if strings.HasPrefix(s[end:], Ellipsis) {
				s = s[:start] + Mask + s[end:]
			}
			from = start + 1
		}
	}
	return s
}

func (set *secretSet) text(s string) string {
	if set == nil {
		return s
	}
	// The body forms include each secret itself. A reported string can be HTML
	// source, a URL or embedded JSON, which write a secret in an escaped form.
	for _, form := range set.bodyForms {
		s = strings.ReplaceAll(s, form, Mask)
	}
	return s
}

// Value returns a masked copy of v.
//
// v is first normalized to the JSON shape it reports on the wire, then every
// string leaf of that tree is masked. Scanning the decoded tree rather than the
// encoded text is what makes the scan sound: json.Marshal escapes &, <, >, "
// and \, so a secret holding any of them has no literal form in the encoded
// bytes. Object keys are left alone, so no contract field can be renamed or
// dropped, and the result is always valid JSON.
//
// A value that cannot be normalized is replaced by the mask. This is a security
// seam: it fails closed.
func (r *Redactor) Value(v any) any {
	return r.load().value(v)
}

func (set *secretSet) value(v any) any {
	if set == nil || v == nil {
		return v
	}
	tree, err := jsonTree(v)
	if err != nil {
		return Mask
	}
	return set.mask(tree)
}

// mapValues is value for a map, keeping the map type. A value that cannot be
// normalized yields an empty map rather than the original.
func (set *secretSet) mapValues(values map[string]any) map[string]any {
	if set == nil || values == nil {
		return values
	}
	masked, ok := set.value(values).(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return masked
}

// Error returns err with its message masked, preserving a UserError's code so
// the engine's user-fault classification survives.
func (r *Redactor) Error(err error) error {
	return r.load().maskError(err)
}

func (set *secretSet) maskError(err error) error {
	if set == nil || err == nil {
		return err
	}
	masked := set.text(err.Error())
	if masked == err.Error() {
		return err
	}
	if userErr, ok := spi.AsUserError(err); ok {
		return spi.NewUserError(userErr.Code, set.text(userErr.Message), nil)
	}
	return errors.New(masked)
}

// mask walks a decoded JSON tree in place, masking every string leaf and every
// number equal to a learned secret output value. The tree
// is always a fresh copy produced by jsonTree, so mutating it cannot reach the
// caller's value.
func (set *secretSet) mask(v any) any {
	switch value := v.(type) {
	case string:
		return set.text(value)
	case json.Number:
		if _, learned := set.learned[value.String()]; learned {
			return Mask
		}
		return value
	case []any:
		for i, item := range value {
			value[i] = set.mask(item)
		}
		return value
	case map[string]any:
		set.seal(value)
		for key, item := range value {
			if set.refersToWithheld(key) {
				value[key] = Mask
				continue
			}
			encoded, isText := item.(string)
			if key == responseBodyField && isText {
				value[key] = set.maskBase64(encoded)
				continue
			}
			value[key] = set.mask(item)
		}
		return value
	default:
		return v
	}
}

// keptWhenSealed reports whether a node result field stays in the report of a
// node that produced a withheld value: the runner writes it itself, or it is
// masked by name.
func keptWhenSealed(field string) bool {
	switch field {
	case "node_id", "display_name", "node_type", "run_when", "inputs", "outputs",
		"error_code", "error_message", "skip_reason", "missing_inputs", "executed_at",
		durationField, "response_status_code", "http_calls", "assertion_results":
		return true
	}
	return false
}

// sealedOutputs names the outputs of a node that carry what it read: the
// message of an email wait, or what a statement, command, shell or page returned. A
// withheld value of that node came from it, so each of them can hold it.
func sealedOutputs(kind spi.Kind) []string {
	if kind == spi.KindEmailWait {
		return []string{"subject", "text", "html", "links", "first_link", "code"}
	}
	if kind == spi.KindPostgres {
		return []string{"rows"}
	}
	if kind == spi.KindRedis {
		return []string{"reply"}
	}
	if kind == spi.KindBash {
		return []string{"stdout", "stderr"}
	}
	if kind == spi.KindBrowser {
		return []string{"values", "title", "final_url"}
	}
	return nil
}

// maskSealedOutputs masks the outputs of a sealed node that carry what it read.
func maskSealedOutputs(fields map[string]any) {
	kind := spi.Kind(fmt.Sprint(fields["node_type"]))
	outputs, ok := fields["outputs"].(map[string]any)
	if !ok {
		return
	}
	for _, name := range sealedOutputs(kind) {
		if _, present := outputs[name]; present {
			outputs[name] = Mask
		}
	}
}

// seal reduces a node result whose node produced a withheld value to the
// fields that cannot carry it, masks that node's withheld outputs by name and
// the values its assertions compared. A withheld value cannot be found by
// value, so this fails closed: the request, response and child detail go.
func (set *secretSet) seal(fields map[string]any) {
	nodeID, isText := fields["node_id"].(string)
	if _, isResult := fields["node_type"]; !isText || !isResult {
		return
	}
	if _, sealed := set.sealed[nodeID]; !sealed {
		set.maskOutputsByName(nodeID, fields["outputs"])
		return
	}
	for key := range fields {
		if !keptWhenSealed(key) {
			delete(fields, key)
		}
	}
	set.maskOutputsByName(nodeID, fields["outputs"])
	maskSealedOutputs(fields)
	maskComparedValues(fields["assertion_results"])
}

// maskComparedValues masks the actual and expected values of assertion results, and
// the error of one that could not compare them, which can quote them.
func maskComparedValues(results any) {
	assertions, ok := results.([]any)
	if !ok {
		return
	}
	for _, assertion := range assertions {
		compared, isObject := assertion.(map[string]any)
		if !isObject {
			continue
		}
		for _, key := range []string{"actual", "expected", "error"} {
			if _, present := compared[key]; present {
				compared[key] = Mask
			}
		}
	}
}

// maskOutputsByName masks each withheld output of nodeID in its outputs map.
func (set *secretSet) maskOutputsByName(nodeID string, outputs any) {
	values, ok := outputs.(map[string]any)
	if !ok {
		return
	}
	for name := range values {
		if _, withheld := set.withheld[outputRef(nodeID, name)]; withheld {
			values[name] = Mask
		}
	}
}

// refersToWithheld reports whether key is a withheld reference or a path into
// one, such as "mint.pin" or "mint.pin.0": the key of a consumer's input, a
// flow's final output or a module's child_final_outputs.
func (set *secretSet) refersToWithheld(key string) bool {
	if len(set.withheld) == 0 {
		return false
	}
	for i := range len(key) {
		if key[i] != '.' {
			continue
		}
		if _, withheld := set.withheld[key[:i]]; withheld {
			return true
		}
	}
	_, withheld := set.withheld[key]
	return withheld
}

// maskBase64 masks the bytes encoded in a response_body. The encoded string is
// scanned as text as well: not every value is base64 of something, and one that
// merely fits the alphabet decodes to bytes the secret is absent from, so it
// would otherwise ship whole.
func (set *secretSet) maskBase64(encoded string) string {
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return set.text(encoded)
	}
	masked := set.maskBody(decoded)
	if masked != string(decoded) {
		return base64.StdEncoding.EncodeToString([]byte(masked))
	}
	if set.text(encoded) == encoded {
		return encoded
	}
	// Masking inside the encoded text would leave a body nobody can decode, so
	// the whole body is replaced instead.
	return base64.StdEncoding.EncodeToString([]byte(Mask))
}

// maskBody masks a decoded response body, returning it unchanged when nothing
// matched so a body carrying no secret keeps its exact bytes.
//
// A body that parses as JSON is masked as a tree, for the reason Value is: the
// server wrote it through its own encoder, so a secret holding &, <, >, " or \
// has no literal form in these bytes. A body that does not parse — an event
// stream, NDJSON, a truncated response — is masked as text against every form a
// JSON encoder writes a secret in.
func (set *secretSet) maskBody(decoded []byte) string {
	if !json.Valid(decoded) {
		return set.text(string(decoded))
	}
	tree, err := decodeJSON(decoded)
	if err != nil {
		return set.text(string(decoded))
	}
	before, err := json.Marshal(tree)
	if err != nil {
		return set.text(string(decoded))
	}
	after, err := json.Marshal(set.mask(tree))
	if err != nil {
		return Mask
	}
	if bytes.Equal(before, after) {
		return string(decoded)
	}
	return string(after)
}

// jsonTree normalizes v to its wire shape: maps, slices, strings, bools, nil
// and json.Number (which keeps a number's exact literal form).
func jsonTree(v any) (any, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return decodeJSON(encoded)
}

func decodeJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var tree any
	if err := decoder.Decode(&tree); err != nil {
		return nil, err
	}
	return tree, nil
}
