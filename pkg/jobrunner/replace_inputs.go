package jobrunner

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
)

// ReplaceInputs puts the caller's own values in place of those of the claim, in
// the flow and in every referenced flow that has a value of its own for the name:
// that one would win over the value of its caller. A name is secret when secret
// has it, or when the claim calls it secret anywhere. The value of a secret name
// becomes text, as a secret of the claim is, because a number is not masked. The
// secrets that go out of the Job stay masked in its result. The maps that the Job
// shares with others stay as they are.
func (j *Job) ReplaceInputs(values map[string]any, secret []string) {
	if len(values) == 0 {
		return
	}
	claimed := slices.Clone(j.SecretInputKeys)
	for _, referenced := range j.ReferencedFlows {
		claimed = append(claimed, referenced.SecretInputKeys...)
	}
	kept := func(name string) bool { _, replaced := values[name]; return !replaced }
	claimed = slices.DeleteFunc(claimed, kept)
	secret = slices.DeleteFunc(slices.Concat(secret, claimed), kept)

	values = maps.Clone(values)
	for _, name := range secret {
		values[name] = asText(values[name])
	}
	j.replacedSecrets = slices.Clone(j.replacedSecrets)
	for _, name := range claimed {
		j.keepMasked(j.Inputs, name)
		for _, referenced := range j.ReferencedFlows {
			j.keepMasked(referenced.InputOverrides, name)
		}
	}

	inputs := maps.Clone(values)
	for name, value := range j.Inputs {
		if kept(name) {
			inputs[name] = value
		}
	}
	j.Inputs = inputs
	j.SecretInputKeys = union(j.SecretInputKeys, secret)

	flows := make(flow.ReferencedFlowRegistry, len(j.ReferencedFlows))
	for id, referenced := range j.ReferencedFlows {
		referenced.InputOverrides = maps.Clone(referenced.InputOverrides)
		for name := range referenced.InputOverrides {
			if value, replaced := values[name]; replaced {
				referenced.InputOverrides[name] = value
			}
		}
		referenced.SecretInputKeys = union(referenced.SecretInputKeys, secret)
		flows[id] = referenced
	}
	j.ReferencedFlows = flows
}

func (j *Job) keepMasked(inputs map[string]any, name string) {
	if value, given := inputs[name]; given {
		j.replacedSecrets = append(j.replacedSecrets, asText(value))
	}
}

// asText is value as text: the form that JSON writes when it is not text already.
func asText(value any) string {
	if text, isText := value.(string); isText {
		return text
	}
	written, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(written)
}

func union(left, right []string) []string {
	both := slices.Concat(left, right)
	slices.Sort(both)
	return slices.Compact(both)
}
