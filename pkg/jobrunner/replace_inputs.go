package jobrunner

import (
	"maps"
	"slices"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
)

// ReplaceInputs puts the caller's own values in place of those of the claim, in
// the flow and in every referenced flow that has a value of its own for the name:
// that one would win over the value of its caller. A name is secret when secret
// has it, or when the claim calls it secret anywhere. The maps that the Job shares
// with others stay as they are.
func (j *Job) ReplaceInputs(values map[string]any, secret []string) {
	if len(values) == 0 {
		return
	}
	declared := slices.Concat(secret, j.SecretInputKeys)
	for _, referenced := range j.ReferencedFlows {
		declared = append(declared, referenced.SecretInputKeys...)
	}
	secret = slices.DeleteFunc(declared, func(name string) bool {
		_, replaced := values[name]
		return !replaced
	})

	inputs := maps.Clone(values)
	for name, value := range j.Inputs {
		if _, replaced := values[name]; !replaced {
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

func union(left, right []string) []string {
	both := slices.Concat(left, right)
	slices.Sort(both)
	return slices.Compact(both)
}
