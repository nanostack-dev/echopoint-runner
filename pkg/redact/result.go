package redact

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// maskedResult reports a node result whose every field is free of secret
// values. It serializes as the original result's JSON tree with the secrets
// replaced, which is why it needs no knowledge of the concrete result types and
// their request/response fields.
type maskedResult struct {
	spi.BaseExecutionResult

	encoded json.RawMessage
}

func (m *maskedResult) MarshalJSON() ([]byte, error) {
	return m.encoded, nil
}

// Result returns a masked copy of result. The original is left untouched: while
// a flow runs it is still the engine's live value, feeding downstream nodes.
func (r *Redactor) Result(result spi.AnyResult) spi.AnyResult {
	return r.maskResult(r.load(), result)
}

// maskedEntry is a node result masked against one secret set snapshot.
type maskedEntry struct {
	set    *secretSet
	masked spi.AnyResult
}

// maskResult masks result against set once: a run reports each node result in
// its node.finished event, in flow.finished and in the returned flow result,
// and masking re-encodes the whole result, response body included. A result
// masked against the same snapshot is reused; a value learned since masks it
// again.
func (r *Redactor) maskResult(set *secretSet, result spi.AnyResult) spi.AnyResult {
	if set == nil || result == nil {
		return result
	}
	cacheable := reflect.ValueOf(result).Kind() == reflect.Pointer
	if cacheable {
		r.cacheMu.Lock()
		entry, found := r.masked[result]
		r.cacheMu.Unlock()
		if found && entry.set == set {
			return entry.masked
		}
	}
	masked := set.result(result)
	if cacheable {
		r.cacheMu.Lock()
		if r.masked == nil {
			r.masked = make(map[spi.AnyResult]maskedEntry)
		}
		r.masked[result] = maskedEntry{set: set, masked: masked}
		r.cacheMu.Unlock()
	}
	return masked
}

func (set *secretSet) result(result spi.AnyResult) spi.AnyResult {
	if set == nil || result == nil {
		return result
	}
	base := spi.BaseExecutionResult{
		NodeID:      result.GetNodeID(),
		DisplayName: result.GetDisplayName(),
		NodeType:    result.GetNodeType(),
		Inputs:      set.mapValues(result.GetInputs()),
		Outputs:     set.outputs(result.GetNodeID(), result.GetOutputs()),
		Error:       set.maskError(result.GetError()),
		ExecutedAt:  result.GetExecutedAt(),
	}
	return &maskedResult{BaseExecutionResult: base, encoded: set.encodeMasked(result, base)}
}

// outputs masks a node's outputs by value, then its withheld ones by name.
func (set *secretSet) outputs(nodeID string, values map[string]any) map[string]any {
	masked := set.mapValues(values)
	set.maskOutputsByName(nodeID, masked)
	return masked
}

// encodeMasked serializes the masked form of result. Any failure falls back to
// the masked base fields alone: losing the node-kind detail is the closed side
// of this seam, reporting the unmasked original is not.
func (set *secretSet) encodeMasked(result spi.AnyResult, base spi.BaseExecutionResult) json.RawMessage {
	if tree, err := jsonTree(result); err == nil {
		if encoded, marshalErr := json.Marshal(set.maskResultTree(tree)); marshalErr == nil {
			return encoded
		}
	}
	fallback, err := json.Marshal(base)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return fallback
}

// maskResultTree masks a node result's tree, keeping the fields the runner
// writes itself.
func (set *secretSet) maskResultTree(tree any) any {
	identity := identityFields(tree)
	calls := detachHTTPCalls(tree)
	reattachBrowserFields := detachBrowserFields(tree)
	masked := set.mask(tree)
	fields, ok := masked.(map[string]any)
	if !ok {
		return masked
	}
	for name, value := range identity {
		if _, kept := fields[name]; kept {
			fields[name] = value
		}
	}
	if calls != nil {
		fields["http_calls"] = set.stringsOnly().mask(calls)
	}
	reattachBrowserFields(fields)
	set.maskDownloadNames(fields)
	return fields
}

// FlowResult returns a masked copy of the flow result and of every node result
// it carries.
func (r *Redactor) FlowResult(result *spi.FlowExecutionResult) *spi.FlowExecutionResult {
	set := r.load()
	if set == nil || result == nil {
		return result
	}
	masked := *result
	masked.ExecutionResults = make(map[string]spi.AnyResult, len(result.ExecutionResults))
	for nodeID, nodeResult := range result.ExecutionResults {
		masked.ExecutionResults[nodeID] = r.maskResult(set, nodeResult)
	}
	masked.FinalOutputs = set.mapValues(result.FinalOutputs)
	set.maskSealedFinalOutputs(result, masked.FinalOutputs)
	masked.Error = set.maskError(result.Error)
	if result.ErrorMsg != nil {
		maskedMsg := set.text(*result.ErrorMsg)
		masked.ErrorMsg = &maskedMsg
	}
	return &masked
}

// identityFields copies the fields the runner writes itself, never a target or
// a flow. Masking them could only corrupt the report: a short secret such as
// "1" would rewrite executed_at, a duration could equal a numeric secret, and
// the control plane could no longer decode it.
func identityFields(tree any) map[string]any {
	fields, ok := tree.(map[string]any)
	if !ok {
		return nil
	}
	names := []string{
		"node_id", "node_type", "run_when", "error_code", "executed_at",
		durationField, "response_status_code", "attempts", "iterations", "event_count", "delay_ms",
	}
	identity := make(map[string]any, len(names))
	for _, name := range names {
		if value, present := fields[name]; present {
			identity[name] = value
		}
	}
	return identity
}

// detachHTTPCalls removes a node result's http_calls, whose numbers are
// durations, offsets, status codes and byte counts the runner writes itself.
func detachHTTPCalls(tree any) any {
	fields, ok := tree.(map[string]any)
	if !ok {
		return nil
	}
	calls := fields["http_calls"]
	delete(fields, "http_calls")
	return calls
}

const (
	durationField = "duration_ms"
	stepField     = "step"
	videoField    = "video"
)

// browserLists are the lists in a browser node's result, and the fields of their entries
// that the runner writes itself: positions, sizes, words of a fixed set and the bytes of
// its pictures. What a page or a flow wrote is not among them.
//
//nolint:gochecknoglobals // immutable lookup table
var browserLists = map[string][]string{
	"steps":       {"index", "verb", "status", durationField},
	"screenshots": {stepField, "content_type", "width", "height", "data", "omitted"},
	"pages":       {stepField},
	"dialogs":     {stepField, "type", "answer"},
	"downloads":   {stepField, "bytes"},
	"page_errors": {stepField, "times", "line", "column"},
}

// detachBrowserFields removes the fields of browserLists from a browser node's result, and
// returns a function that puts them back. A short secret can occur in them by chance:
// "pass" in the status of a step, "1280" as a width, "AQI" in the base64 text of a picture.
// Masking it there would only break the report. The runner writes all fields of the video. A
// sealed result has none of the lists left, but it has the video.
func detachBrowserFields(tree any) func(masked map[string]any) {
	fields, _ := tree.(map[string]any)
	if fields["node_type"] != string(spi.KindBrowser) {
		return func(map[string]any) {}
	}
	video, filmed := fields[videoField]
	delete(fields, videoField)
	detached := map[string][]map[string]any{}
	for list, names := range browserLists {
		for _, entry := range objects(fields[list]) {
			own := map[string]any{}
			for _, name := range names {
				if value, present := entry[name]; present {
					own[name] = value
					delete(entry, name)
				}
			}
			detached[list] = append(detached[list], own)
		}
	}
	return func(masked map[string]any) {
		if filmed {
			masked[videoField] = video
		}
		for list, own := range detached {
			for i, entry := range objects(masked[list]) {
				maps.Copy(entry, own[i])
			}
		}
	}
}

// maskDownloadNames masks the whole name of a download that has a secret in the form of a
// file name: the browser writes `a:b` as `a_b`, and whoever saves the file can do so with more
// signs. Masking by value, which comes first, finds only the literal secret.
func (set *secretSet) maskDownloadNames(fields map[string]any) {
	if fields["node_type"] != string(spi.KindBrowser) {
		return
	}
	downloads := objects(fields["downloads"])
	if len(downloads) == 0 || set.forms == nil {
		return
	}
	forms := slices.Clone(set.forms.list)
	for _, secret := range set.secrets {
		forms = append(forms, urlForms(secret)...)
	}
	for _, entry := range downloads {
		name, _ := entry["file"].(string)
		name = asFileName(name)
		if slices.ContainsFunc(forms, func(secret string) bool {
			secret = strings.Trim(asFileName(secret), "_")
			return secret != "" && strings.Contains(name, secret)
		}) {
			entry["file"] = Mask
		}
	}
}

// asFileName puts one "_" in place of all signs that stand together.
func asFileName(text string) string {
	var out strings.Builder
	sign := false
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			out.WriteRune(r)
			sign = false
		} else if !sign {
			out.WriteByte('_')
			sign = true
		}
	}
	return out.String()
}

// objects returns the objects of a list in a JSON tree.
func objects(list any) []map[string]any {
	entries, _ := list.([]any)
	out := make([]map[string]any, 0, len(entries))
	for _, entry := range entries {
		if fields, ok := entry.(map[string]any); ok {
			out = append(out, fields)
		}
	}
	return out
}

// stringsOnly is set masking string leaves only, never a number.
func (set *secretSet) stringsOnly() *secretSet {
	copied := *set
	copied.learned = nil
	return &copied
}

// maskSealedFinalOutputs masks, in the flow's final outputs, what a
// sealed node read: the same outputs its own result masks.
func (set *secretSet) maskSealedFinalOutputs(result *spi.FlowExecutionResult, finalOutputs map[string]any) {
	for nodeID := range set.sealed {
		nodeResult, found := result.ExecutionResults[nodeID]
		if !found {
			continue
		}
		for _, name := range sealedOutputs(nodeResult.GetNodeType()) {
			if _, present := finalOutputs[nodeID+"."+name]; present {
				finalOutputs[nodeID+"."+name] = Mask
			}
		}
	}
}
