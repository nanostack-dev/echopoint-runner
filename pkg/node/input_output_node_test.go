package node_test

import (
	"encoding/json"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseFromJSON_RejectsInputAndOutputNodesByDefault(t *testing.T) {
	withInput := []byte(`{
		"name": "test-with-input",
		"nodes": [
			{
				"id": "input",
				"type": "input",
				"data": {
					"properties": {
						"order_id": {"type": "string"}
					}
				}
			}
		],
		"edges": []
	}`)

	_, err := flow.ParseFromJSON(withInput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input node is not allowed")

	withOutput := []byte(`{
		"name": "test-with-output",
		"nodes": [
			{
				"id": "output",
				"type": "output",
				"data": {
					"properties": {
						"refund_id": {"type": "string", "value": "re_123"}
					}
				}
			}
		],
		"edges": []
	}`)

	_, err = flow.ParseFromJSON(withOutput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "output node is not allowed")
}

func TestParseFromJSONWithOptions_RejectsDuplicateContractNodesAndMissingOutputValue(t *testing.T) {
	twoInputs := []byte(`{
		"name": "two-inputs",
		"nodes": [
			{"id": "in1", "type": "input", "data": {"properties": {"a": {"type": "string"}}}},
			{"id": "in2", "type": "input", "data": {"properties": {"b": {"type": "string"}}}}
		],
		"edges": []
	}`)
	_, err := flow.ParseFromJSONWithOptions(twoInputs, flow.ParseOptions{AllowInputNodes: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most one input node")

	twoOutputs := []byte(`{
		"name": "two-outputs",
		"nodes": [
			{"id": "out1", "type": "output", "data": {"properties": {"a": {"type": "string", "value": "x"}}}},
			{"id": "out2", "type": "output", "data": {"properties": {"b": {"type": "string", "value": "y"}}}}
		],
		"edges": []
	}`)
	_, err = flow.ParseFromJSONWithOptions(twoOutputs, flow.ParseOptions{AllowOutputNodes: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at most one output node")

	missingOutputValue := []byte(`{
		"name": "missing-output-value",
		"nodes": [
			{"id": "output", "type": "output", "data": {"properties": {"a": {"type": "string"}}}}
		],
		"edges": []
	}`)
	_, err = flow.ParseFromJSONWithOptions(missingOutputValue, flow.ParseOptions{AllowOutputNodes: true})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `requires a value`)

	// Direct execution of an OutputNode constructed without a value returns OUTPUT_VALUE_MISSING.
	directOut := &node.OutputNode{
		ID: "output", NodeType: spi.KindOutput,
		Data: node.OutputData{
			Properties: map[string]node.OutputProperty{
				"a": {Type: "string"},
			},
		},
	}
	res, execErr := directOut.Execute(spi.ExecutionContext{})
	require.Error(t, execErr)
	assert.Equal(t, "OUTPUT_VALUE_MISSING", wireErrorCode(t, res))
}

func TestParseFromJSON_RejectsInputAndOutputNodesInsideLoopAndPollBodies(t *testing.T) {
	loopWithInput := []byte(`{
		"name": "loop-bypass",
		"nodes": [
			{
				"id": "loop1",
				"type": "loop",
				"data": {
					"items": ["a"],
					"body": {
						"nodes": [
							{"id": "in1", "type": "input", "data": {"properties": {"x": {"type": "string"}}}}
						],
						"edges": []
					}
				}
			}
		],
		"edges": []
	}`)
	_, err := flow.ParseFromJSON(loopWithInput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not allowed inside a loop or poll body")

	pollWithOutput := []byte(`{
		"name": "poll-bypass",
		"nodes": [
			{
				"id": "poll1",
				"type": "poll",
				"data": {
					"interval_ms": 10,
					"max_attempts": 1,
					"body": {
						"nodes": [
							{"id": "out1", "type": "output", "data": {"properties": {"x": {"type": "string", "value": "ok"}}}}
						],
						"edges": []
					}
				}
			}
		],
		"edges": []
	}`)
	_, err = flow.ParseFromJSON(pollWithOutput)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not allowed inside a loop or poll body")
}

func TestParseFromJSONWithOptions_ValidatesInputAndOutputNodeReferences(t *testing.T) {
	validFunction := []byte(`{
		"name": "refund-function",
		"nodes": [
			{
				"id": "input",
				"type": "input",
				"data": {
					"required": ["order_id"],
					"properties": {
						"order_id": {"type": "string", "description": "Order ID"}
					}
				}
			},
			{
				"id": "output",
				"type": "output",
				"data": {
					"properties": {
						"confirmed_order": {"type": "string", "value": "{{input.order_id}}"}
					}
				}
			}
		],
		"edges": [
			{"id": "e1", "source": "input", "target": "output", "type": "success"}
		]
	}`)

	parsed, err := flow.ParseFromJSONWithOptions(validFunction, flow.ParseOptions{
		AllowInputNodes:  true,
		AllowOutputNodes: true,
	})
	require.NoError(t, err)
	require.Len(t, parsed.Nodes, 2)

	// Referencing an undeclared property on the input node fails parse-time validation.
	invalidRef := []byte(`{
		"name": "broken-function",
		"nodes": [
			{
				"id": "input",
				"type": "input",
				"data": {
					"properties": {
						"order_id": {"type": "string"}
					}
				}
			},
			{
				"id": "output",
				"type": "output",
				"data": {
					"properties": {
						"confirmed_order": {"type": "string", "value": "{{input.missing_field}}"}
					}
				}
			}
		],
		"edges": [
			{"id": "e1", "source": "input", "target": "output", "type": "success"}
		]
	}`)

	_, err = flow.ParseFromJSONWithOptions(invalidRef, flow.ParseOptions{
		AllowInputNodes:  true,
		AllowOutputNodes: true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing_field")
}

func TestInputAndOutputNodes_ExecuteEndToEndWithValidationDefaultsAndRedaction(t *testing.T) {
	functionJSON := []byte(`{
		"name": "provision-function",
		"nodes": [
			{
				"id": "input",
				"type": "input",
				"data": {
					"required": ["email", "seats"],
					"properties": {
						"email": {"type": "string", "format": "email"},
						"seats": {"type": "integer"},
						"plan": {"type": "string", "enum": ["starter", "pro"], "default": "pro"},
						"api_secret": {"type": "string", "secret": true, "default": "sec_live_998877"}
					}
				}
			},
			{
				"id": "output",
				"type": "output",
				"data": {
					"properties": {
						"summary": {"type": "string", "value": "{{input.email}}:{{input.plan}}"},
						"seats_allocated": {"type": "integer", "value": "{{{input.seats}}}"},
						"echoed_secret": {"type": "string", "value": "{{input.api_secret}}"}
					}
				}
			}
		],
		"edges": [
			{"id": "e1", "source": "input", "target": "output", "type": "success"}
		]
	}`)

	parsed, err := flow.ParseFromJSONWithOptions(functionJSON, flow.ParseOptions{
		AllowInputNodes:  true,
		AllowOutputNodes: true,
	})
	require.NoError(t, err)

	// 1. Valid execution with default plan and secret input masking.
	res, err := runner.Run(*parsed, map[string]any{
		"email": "alice@nanostack.dev",
		"seats": 5,
	})
	require.NoError(t, err)
	require.True(t, res.Success)
	assert.Equal(t, "alice@nanostack.dev:pro", res.FinalOutputs["output.summary"])
	assert.Equal(t, json.Number("5"), res.FinalOutputs["output.seats_allocated"])
	assert.Equal(t, "***", res.FinalOutputs["output.echoed_secret"])
	assert.Equal(t, "***", res.FinalOutputs["input.api_secret"])

	// 2. Missing required input fails with INPUT_REQUIRED.
	resMissing, err := runner.Run(*parsed, map[string]any{
		"seats": 5,
	})
	require.Error(t, err)
	require.NotNil(t, resMissing)
	assert.Equal(t, "INPUT_REQUIRED", wireErrorCode(t, resMissing.ExecutionResults["input"]))

	// 3. Invalid type or format fails with INPUT_INVALID.
	resBadType, err := runner.Run(*parsed, map[string]any{
		"email": "not-an-email",
		"seats": 5,
	})
	require.Error(t, err)
	require.NotNil(t, resBadType)
	assert.Equal(t, "INPUT_INVALID", wireErrorCode(t, resBadType.ExecutionResults["input"]))

	// 4. Parent flow calling the function without manual output_bindings can
	// reference auto-exported outputs directly in downstream nodes.
	parentJSON := []byte(`{
		"name": "test-calling-function",
		"nodes": [
			{
				"id": "call_provision",
				"type": "module",
				"data": {
					"flow_id": "fn-provision",
					"input_bindings": {
						"email": "bob@nanostack.dev",
						"seats": 10
					}
				}
			},
			{
				"id": "use_summary",
				"type": "set_variable",
				"data": {
					"variables": {
						"greeting": "Provisioned {{call_provision.summary}}"
					}
				}
			}
		],
		"edges": [
			{"id": "e1", "source": "call_provision", "target": "use_summary", "type": "success"}
		]
	}`)

	parentParsed, err := flow.ParseFromJSON(parentJSON)
	require.NoError(t, err)

	parentRes, err := engine.ExecuteFlowDefinition(*parentParsed, map[string]any{}, &engine.Options{
		ModuleResolver: staticResolver{
			"fn-provision": spi.ResolvedModuleFlow{
				FlowDefinition: functionJSON,
			},
		},
	})
	require.NoError(t, err)
	require.True(t, parentRes.Success)
	assert.Equal(t, "bob@nanostack.dev:pro", parentRes.FinalOutputs["call_provision.summary"])
	assert.Equal(t, "Provisioned bob@nanostack.dev:pro", parentRes.FinalOutputs["use_summary.greeting"])

	// 5. Referencing an undeclared output on the called function fails validation cleanly.
	badParentJSON := []byte(`{
		"name": "test-calling-missing-output",
		"nodes": [
			{
				"id": "call_provision",
				"type": "module",
				"data": {
					"flow_id": "fn-provision",
					"input_bindings": {"email": "bob@nanostack.dev", "seats": 10}
				}
			},
			{
				"id": "use_missing",
				"type": "set_variable",
				"data": {
					"variables": {"bad": "{{call_provision.does_not_exist}}"}
				}
			}
		],
		"edges": [
			{"id": "e1", "source": "call_provision", "target": "use_missing", "type": "success"}
		]
	}`)
	badParentParsed, err := flow.ParseFromJSON(badParentJSON)
	require.NoError(t, err)

	_, err = engine.ExecuteFlowDefinition(*badParentParsed, map[string]any{}, &engine.Options{
		ModuleResolver: staticResolver{
			"fn-provision": spi.ResolvedModuleFlow{FlowDefinition: functionJSON},
		},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does_not_exist")
}

type staticResolver map[string]spi.ResolvedModuleFlow

func (s staticResolver) ResolveFlow(flowID string) (spi.ResolvedModuleFlow, bool) {
	resolved, ok := s[flowID]
	return resolved, ok
}

func wireErrorCode(t *testing.T, res spi.AnyResult) string {
	t.Helper()
	encoded, err := json.Marshal(res)
	require.NoError(t, err)
	var wire struct {
		ErrorCode string `json:"error_code"`
	}
	require.NoError(t, json.Unmarshal(encoded, &wire))
	return wire.ErrorCode
}

func TestContractNodes_ReportAnInvalidValueOnce(t *testing.T) {
	const want = `property "email" must be a valid email address`
	input := &node.InputNode{Data: node.InputData{Properties: map[string]node.InputProperty{
		"email": {Type: "string", Format: "email"},
	}}}
	output := &node.OutputNode{Data: node.OutputData{Properties: map[string]node.OutputProperty{
		"email": {Type: "string", Format: "email", Value: "nope"},
	}}}

	_, inputErr := input.Execute(spi.ExecutionContext{FlowInputs: map[string]any{"email": "nope"}})
	_, outputErr := output.Execute(spi.ExecutionContext{})

	require.EqualError(t, inputErr, want)
	require.EqualError(t, outputErr, want)
}

func TestContractNodes_ReadAPropertyWhoseNameHasSurroundingSpaces(t *testing.T) {
	output := &node.OutputNode{Data: node.OutputData{Properties: map[string]node.OutputProperty{
		" total ": {Value: "x"},
	}}}
	result, err := output.Execute(spi.ExecutionContext{})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"total": "x"}, result.GetOutputs())

	input := &node.InputNode{Data: node.InputData{Properties: map[string]node.InputProperty{
		" plan ": {Type: "string", Default: "pro"},
	}}}
	result, err = input.Execute(spi.ExecutionContext{})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"plan": "pro"}, result.GetOutputs())
}

const optionalInputFunction = `{
	"name": "greet",
	"nodes": [
		{"id": "input", "type": "input", "data": {
			"required": ["email"],
			"properties": {
				"email": {"type": "string"},
				"nickname": {"type": "string"},
				"seats": {"type": "integer"},
				"tone": {"type": "string", "default": "calm"}
			}
		}},
		{"id": "typed", "type": "set_variable", "data": {"variables": {
			"body": {"nickname": "{{{input.nickname}}}", "seats": "{{{input.seats}}}"},
			"text": "Hello {{input.nickname}}!"
		}}},
		{"id": "named", "type": "branch", "data": {
			"target": "{{input.nickname}}",
			"cases": [{"when": {"extractor_type": "body", "operator_type": "empty"}, "target": "without_name"}],
			"default": "with_name"
		}},
		{"id": "with_name", "type": "delay", "data": {"duration": 0}},
		{"id": "without_name", "type": "delay", "data": {"duration": 0}},
		{"id": "output", "type": "output", "data": {"properties": {
			"text": {"type": "string", "value": "{{typed.text}}"},
			"tone": {"type": "string", "value": "{{input.tone}}"}
		}}}
	],
	"edges": [
		{"id": "e1", "source": "input", "target": "typed", "type": "success"},
		{"id": "e2", "source": "typed", "target": "named", "type": "success"},
		{"id": "e3", "source": "named", "target": "without_name", "type": "success"},
		{"id": "e4", "source": "named", "target": "with_name", "type": "success"},
		{"id": "e5", "source": "typed", "target": "output", "type": "success"}
	]
}`

func TestInputNode_AnOptionalInputLeftEmptyIsNull(t *testing.T) {
	parsed, err := flow.ParseFromJSONWithOptions([]byte(optionalInputFunction), flow.ParseOptions{
		AllowInputNodes: true, AllowOutputNodes: true,
	})
	require.NoError(t, err)

	for name, inputs := range map[string]map[string]any{
		"left out": {"email": "a@nanostack.dev"},
		"null":     {"email": "a@nanostack.dev", "nickname": nil, "seats": nil, "tone": nil},
	} {
		t.Run(name, func(t *testing.T) {
			res, runErr := runner.Run(*parsed, inputs)
			require.NoError(t, runErr)

			assert.Equal(t, map[string]any{
				"email": "a@nanostack.dev", "nickname": nil, "seats": nil, "tone": "calm",
			}, res.ExecutionResults["input"].GetOutputs())
			assert.Equal(t, map[string]any{"nickname": nil, "seats": nil}, res.FinalOutputs["typed.body"])
			assert.Equal(t, "Hello !", res.FinalOutputs["output.text"])
			assert.Equal(t, "calm", res.FinalOutputs["output.tone"])
			assert.Equal(t, "without_name", res.FinalOutputs["named.matched"], "a condition sees an empty value")
		})
	}

	res, err := runner.Run(*parsed, map[string]any{"email": "a@nanostack.dev", "nickname": "Al", "seats": 2})
	require.NoError(t, err)
	assert.Equal(t, "Hello Al!", res.FinalOutputs["typed.text"])
	assert.Equal(t, "with_name", res.FinalOutputs["named.matched"])

	missing, err := runner.Run(*parsed, map[string]any{"nickname": "Al"})
	require.ErrorContains(t, err, `input "email" is required`)
	assert.Equal(t, "INPUT_REQUIRED", wireErrorCode(t, missing.ExecutionResults["input"]))
}

func TestModuleNode_PassesAnOptionalInputOn(t *testing.T) {
	const outer = `{
		"name": "outer",
		"nodes": [
			{"id": "input", "type": "input", "data": {"properties": {
				"email": {"type": "string"}, "nickname": {"type": "string"},
				"seats": {"type": "integer"}, "tone": {"type": "string"}
			}}},
			{"id": "greet", "type": "module", "data": {"flow_id": "greet", "input_bindings": {
				"email": "{{input.email}}", "nickname": "{{ input.nickname }}",
				"seats": "{{{input.seats}}}", "tone": "{{input.tone}}"
			}}},
			{"id": "output", "type": "output", "data": {"properties": {
				"text": {"type": "string", "value": "{{greet.text}}"},
				"tone": {"type": "string", "value": "{{greet.tone}}"}
			}}}
		],
		"edges": [
			{"id": "e1", "source": "input", "target": "greet", "type": "success"},
			{"id": "e2", "source": "greet", "target": "output", "type": "success"}
		]
	}`
	call := func(t *testing.T, flowID, bindings string) (*spi.FlowExecutionResult, error) {
		t.Helper()
		parent, err := flow.ParseFromJSON([]byte(`{"name": "caller", "nodes": [
			{"id": "call", "type": "module", "data": {"flow_id": "` + flowID + `", "input_bindings": ` + bindings + `}}
		], "edges": []}`))
		require.NoError(t, err)
		return engine.ExecuteFlowDefinition(*parent, map[string]any{}, &engine.Options{
			ModuleResolver: staticResolver{
				"greet": spi.ResolvedModuleFlow{FlowDefinition: []byte(optionalInputFunction)},
				"outer": spi.ResolvedModuleFlow{FlowDefinition: []byte(outer)},
			},
		})
	}

	for _, flowID := range []string{"greet", "outer"} {
		t.Run(flowID+" without its optional inputs", func(t *testing.T) {
			res, err := call(t, flowID, `{"email": "a@nanostack.dev"}`)
			require.NoError(t, err)
			assert.Equal(t, "Hello !", res.FinalOutputs["call.text"])
			assert.Equal(t, "calm", res.FinalOutputs["call.tone"], "the default of the called function applies")
		})
		t.Run(flowID+" with its optional inputs", func(t *testing.T) {
			res, err := call(t, flowID,
				`{"email": "a@nanostack.dev", "nickname": "Al", "seats": 2, "tone": "loud"}`)
			require.NoError(t, err)
			assert.Equal(t, "Hello Al!", res.FinalOutputs["call.text"])
			assert.Equal(t, "loud", res.FinalOutputs["call.tone"])
		})
		t.Run(flowID+" without its required input", func(t *testing.T) {
			_, err := call(t, flowID, `{"nickname": "Al"}`)
			require.ErrorContains(t, err, `input "email" is required`)
		})
	}
}

func TestInputNode_ALoopOverAnEmptyDefaultListRunsNoItem(t *testing.T) {
	parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name": "each", "nodes": [
		{"id": "input", "type": "input", "data": {"properties": {
			"shops": {"type": "array", "default": []}
		}}},
		{"id": "loop", "type": "loop", "data": {"items": "{{input.shops}}", "body": {"nodes": [
			{"id": "wait", "type": "delay", "data": {"duration": 0}}
		], "edges": []}}}
	], "edges": [{"id": "e1", "source": "input", "target": "loop", "type": "success"}]}`),
		flow.ParseOptions{AllowInputNodes: true})
	require.NoError(t, err)

	res, err := runner.Run(*parsed, map[string]any{})
	require.NoError(t, err)
	assert.Equal(t, 0, res.FinalOutputs["loop.count"])
}

func TestInputNode_AFieldOfAnObjectLeftEmptyIsNotFound(t *testing.T) {
	parsed, err := flow.ParseFromJSONWithOptions([]byte(`{"name": "ship", "nodes": [
		{"id": "input", "type": "input", "data": {"properties": {
			"address": {"type": "object"}, "token": {"type": "string", "secret": true}
		}}},
		{"id": "label", "type": "set_variable", "data": {"variables": {
			"city": "{{input.address.city}}", "token": "[{{input.token}}]"
		}}}
	], "edges": [{"id": "e1", "source": "input", "target": "label", "type": "success"}]}`),
		flow.ParseOptions{AllowInputNodes: true})
	require.NoError(t, err)

	_, err = runner.Run(*parsed, map[string]any{})
	require.ErrorContains(t, err, `step "input" gave no output "address.city"`)

	res, err := runner.Run(*parsed, map[string]any{"address": map[string]any{"city": "Lyon"}})
	require.NoError(t, err)
	assert.Equal(t, "Lyon", res.FinalOutputs["label.city"])
	assert.Equal(t, "[]", res.FinalOutputs["label.token"], "a secret left empty is no text either")
}
