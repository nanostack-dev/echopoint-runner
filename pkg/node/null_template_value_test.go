package node_test

import (
	"net/http"
	"testing"

	node "github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/operators"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A reference whose value is null (an output declared but nothing extracted, or
// a JSON null) used to render as Go's "<nil>" text. These tests pin that it now
// fails the node that references it, naming the reference.

func requireNoValueError(t *testing.T, err error, ref string) {
	t.Helper()
	require.Error(t, err)
	assert.Equal(t, node.TemplateValueMissingCode, spi.ErrorCode(err))
	assert.Contains(t, err.Error(), "{{"+ref+"}}")
	assert.NotContains(t, err.Error(), "<nil>")
}

func TestResolveAssertions_NullOutputFailsInsteadOfComparingAsText(t *testing.T) {
	// The postmortem case: not_equals {{before.generation}} against a counter
	// that is missing on both reads passed, comparing "<nil>" with null.
	ctx := spi.ExecutionContext{
		AllOutputs: node.NewOutputView(map[string]map[string]any{
			"before": {"generation": nil},
		}),
	}
	for _, template := range []string{"{{before.generation}}", "{{{before.generation}}}"} {
		t.Run(template, func(t *testing.T) {
			resolved, err := node.ResolveAssertions(ctx, []node.CompositeAssertion{
				{OperatorType: operators.OperatorTypeNotEquals, ExpectedValue: template},
			})
			if err == nil {
				passed, _ := operators.Compare(operators.OperatorTypeNotEquals, nil, resolved[0].ExpectedValue)
				t.Fatalf("expected value %q resolved without error; not_equals against null passed=%v",
					resolved[0].ExpectedValue, passed)
			}
			assert.Equal(t, "ASSERTION_FAILED", spi.ErrorCode(err))
			assert.Contains(t, err.Error(), "{{before.generation}}")
		})
	}
}

func TestTemplateResolver_TextReferenceToANullValueFails(t *testing.T) {
	variables := map[string]any{"user.id": nil, "user": nil}
	for _, template := range []string{"/users/{{user.id}}", "{{user.id}}", "{{ user.id }}"} {
		t.Run(template, func(t *testing.T) {
			resolved, err := node.NewTemplateResolver(variables).Resolve(template)
			requireNoValueError(t, err, "user.id")
			assert.Nil(t, resolved)
		})
	}
}

func TestTemplateResolver_NullNestedInAPathFails(t *testing.T) {
	variables := map[string]any{"account": map[string]any{"id": nil}}

	_, err := node.NewTemplateResolver(variables).Resolve(map[string]any{
		"body": []any{"id={{account.id}}"},
	})

	requireNoValueError(t, err, "account.id")
}

func TestTemplateResolver_RawReferenceToANullValueKeepsNull(t *testing.T) {
	resolved, err := node.NewTemplateResolver(map[string]any{"user.id": nil}).Resolve("{{{user.id}}}")

	require.NoError(t, err)
	assert.Nil(t, resolved)
}

func TestTemplateResolver_NullInsideAnObjectStillRendersAsJSON(t *testing.T) {
	variables := map[string]any{"filter": map[string]any{"tag": nil}}

	assert.Equal(t, `q={"tag":null}`, resolveTemplate(t, variables, "q={{filter}}"))
}

func TestFormatTemplateValue_NullRendersEmptyNotGoSyntax(t *testing.T) {
	assert.Empty(t, node.FormatTemplateValue(nil))
}

func TestPrepareRequest_NullReferenceFailsTheRequest(t *testing.T) {
	inputs := map[string]any{"read.id": nil}
	cases := map[string]node.RequestData{
		"url":    {URL: "https://example.com/items/{{read.id}}"},
		"header": {URL: "https://example.com", Headers: map[string]string{"X-Id": "{{read.id}}"}},
		"body":   {URL: "https://example.com", Body: map[string]any{"id": "{{read.id}}"}},
		"query":  {URL: "https://example.com", QueryParams: map[string]any{"id": "{{read.id}}"}},
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			data.Method = http.MethodPost
			data.Timeout = 1000
			reqNode := &node.RequestNode{
				ID: "step", NodeType: spi.KindRequest,
				Data: data,
			}

			_, _, _, err := node.PrepareRequestForTest(reqNode, inputs)

			requireNoValueError(t, err, "read.id")
		})
	}
}

func TestPrepareRequest_RawNullKeepsJSONNullInTheBody(t *testing.T) {
	reqNode := &node.RequestNode{
		ID: "step", NodeType: spi.KindRequest,
		Data: node.RequestData{
			Method: http.MethodPost, URL: "https://example.com", Timeout: 1000,
			Body: map[string]any{"parent": "{{{read.id}}}"},
		},
	}

	_, _, body, err := node.PrepareRequestForTest(reqNode, map[string]any{"read.id": nil})

	require.NoError(t, err)
	assert.Equal(t, map[string]any{"parent": nil}, body)
}

func TestSetVariableNode_NullReferenceFails(t *testing.T) {
	n := newSetVariableNode(map[string]any{"label": "{{read.id}}"})

	_, err := n.Execute(spi.ExecutionContext{Inputs: map[string]any{"read.id": nil}})

	requireNoValueError(t, err, "read.id")
}

func TestAssertNode_NullTargetReferenceFails(t *testing.T) {
	n := &node.AssertNode{
		ID: "verify", NodeType: spi.KindAssert,
		Data: node.AssertData{Target: "{{read.id}}"},
	}

	_, err := n.Execute(spi.ExecutionContext{Inputs: map[string]any{"read.id": nil}})

	requireNoValueError(t, err, "read.id")
}

func TestBranchNode_NullTargetReferenceFails(t *testing.T) {
	n := decodeBranch(t, branchWireGT)

	_, err := n.Execute(spi.ExecutionContext{Inputs: map[string]any{"check.status": nil}})

	requireNoValueError(t, err, "check.status")
}

func TestOperators_NullIsReportedAsNullNotGoSyntax(t *testing.T) {
	_, err := operators.Compare(operators.OperatorTypeGreaterThan, float64(1), nil)

	require.Error(t, err)
	assert.NotContains(t, err.Error(), "<nil>")
	assert.Contains(t, err.Error(), "null")
}

func TestAssertFlow_NotEqualsAgainstAMissingEarlierReadFails(t *testing.T) {
	// End to end through the engine: both reads are null, as in the postmortem
	// where the counter was missing before and after.
	flowJSON := []byte(`{
		"name": "missing counter",
		"version": "1.0",
		"nodes": [{
			"id": "verify",
			"display_name": "Counter changed",
			"type": "assert",
			"data": {},
			"assertions": [{
				"extractor_type": "json_path",
				"extractor_data": {"path": "$.after"},
				"operator_type": "not_equals",
				"operator_data": {"value": "{{before}}"}
			}]
		}],
		"edges": []
	}`)

	result, _, err := runAssertFlow(
		t, flowJSON, []string{"before", "after"}, map[string]any{"before": nil, "after": nil},
	)

	require.Error(t, err)
	assert.False(t, result.Success)
	assert.Contains(t, err.Error(), "{{before}}")
}

func TestPrepareRequest_RawNullInAHeaderRendersEmpty(t *testing.T) {
	reqNode := &node.RequestNode{
		ID: "step", NodeType: spi.KindRequest,
		Data: node.RequestData{
			Method: http.MethodGet, URL: "https://example.com", Timeout: 1000,
			Headers: map[string]string{"X-Id": "{{{read.id}}}"},
		},
	}

	_, headers, _, err := node.PrepareRequestForTest(reqNode, map[string]any{"read.id": nil})

	require.NoError(t, err)
	assert.Equal(t, map[string]string{"X-Id": ""}, headers)
}

func TestPrepareRequest_RawNullURLNamesTheTemplate(t *testing.T) {
	reqNode := &node.RequestNode{
		ID: "step", NodeType: spi.KindRequest,
		Data: node.RequestData{Method: http.MethodGet, URL: "{{{read.url}}}", Timeout: 1000},
	}

	_, _, _, err := node.PrepareRequestForTest(reqNode, map[string]any{"read.url": nil})

	require.Error(t, err)
	assert.Equal(t, node.TemplateValueMissingCode, spi.ErrorCode(err))
	assert.Contains(t, err.Error(), "{{{read.url}}}")
	assert.NotContains(t, err.Error(), "<nil>")
}
