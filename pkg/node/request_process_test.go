package node_test

import (
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// applyEnginePass mirrors what engine.applyAssertionsAndOutputs does: evaluate
// the node's assertions and outputs against the context the result exposes via
// AssertionContextProvider, recording assertion results and failing the result on
// error. processResponse itself no longer runs assertions — the engine drives
// them — so these node-level tests exercise that exact pass against a request
// result without standing up a full flow.
func applyEnginePass(n *node.RequestNode, res spi.AnyResult) error {
	provider, ok := res.(node.AssertionContextProvider)
	if !ok {
		return nil
	}
	rc := provider.AssertionContext()
	failer := res.(interface {
		SetAssertionResults([]spi.AssertionResult)
		Fail(error, string)
		MergeOutputs(map[string]any)
	})

	results, assertErr := node.EvaluateAssertions(n.GetAssertions(), rc)
	failer.SetAssertionResults(results)
	if assertErr != nil {
		failer.Fail(assertErr, "ASSERTION_FAILED")
		return assertErr
	}
	produced, err := node.ExtractOutputs(n.GetOutputs(), rc)
	if err != nil {
		failer.Fail(err, "OUTPUT_EXTRACTION_FAILED")
		return err
	}
	failer.MergeOutputs(produced)
	if validateErr := node.ValidateOutputs(n.OutputSchema(), produced); validateErr != nil {
		failer.Fail(validateErr, "OUTPUT_VALIDATION_FAILED")
		return validateErr
	}
	return nil
}
