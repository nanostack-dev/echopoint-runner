//go:build linux || darwin

package runner_test

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// ordinaryNull is how a null that is not an empty optional input reads in text.
// Flows depend on it: DELETE /orders/<nil> is a 404, DELETE /orders/ may not be.
const ordinaryNull = "<nil>"

// nullTarget answers /create with a null id, lists the captured requests and
// emails a wait reads, and answers any other call with what it received.
func nullTarget(t *testing.T) *httptest.Server {
	t.Helper()
	item := func(id, value string) map[string]any {
		return map[string]any{
			"id": id, "received_at": "2026-12-24T12:00:00Z",
			"method": http.MethodPost, "headers": map[string]string{}, "query_params": map[string]string{},
			"body": `{"v":"` + value + `"}`,
			"from": "a@acme.example", "envelope_from": "a@acme.example",
			"to": "b@acme.example", "envelope_to": "b@acme.example", "subject": value, "attachments": []any{},
		}
	}
	answer := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/create", func(w http.ResponseWriter, _ *http.Request) { answer(w, map[string]any{"id": nil}) })
	mux.HandleFunc("/received", func(w http.ResponseWriter, _ *http.Request) {
		answer(w, map[string]any{"count": 2, "total": 2, "items": []any{
			item("got_no_text", "ab"), item("got_"+ordinaryNull, "a"+ordinaryNull+"b"),
		}})
	})
	mux.HandleFunc("/page", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `<!doctype html><label>Name <input id="name"></label><button>Show</button>
			<label>File <input type="file" id="file"></label><p id="out"></p><p id="got"></p>
			<script>document.querySelector("button").onclick = () => { out.textContent = "[" + document.getElementById("name").value + "]" }
			file.onchange = async () => { got.textContent = await file.files[0].text() }</script>`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen := map[string]any{
			"path": r.URL.Path, "query": r.URL.Query(), "body": string(body),
			"text": r.Header.Get("X-Text"), "lone": r.Header.Get("X-Lone"), "raw": r.Header.Get("X-Raw"),
		}
		if strings.HasPrefix(r.URL.Path, "/sse") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: ")
			_ = json.NewEncoder(w).Encode(seen)
			_, _ = io.WriteString(w, "\n")
			return
		}
		answer(w, seen)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// textCase is one step kind that writes the reference REF into text. want is
// the JSON of what it wrote for an ordinary null; an empty optional input gives
// the same without ordinaryNull, or wantEmpty where that is not enough.
type textCase struct {
	step      string
	read      func(t *testing.T, result map[string]any) any
	want      string
	wantEmpty string
}

func field(path ...string) func(*testing.T, map[string]any) any {
	return func(t *testing.T, result map[string]any) any {
		t.Helper()
		var value any = result
		for _, name := range path {
			fields, ok := value.(map[string]any)
			require.True(t, ok, "no %s in %v", name, result)
			value = fields[name]
		}
		return value
	}
}

func expectedValue(t *testing.T, result map[string]any) any {
	t.Helper()
	assertions, _ := result["assertion_results"].([]any)
	require.NotEmpty(t, assertions, "%v", result)
	return assertions[0].(map[string]any)["expected"]
}

const valueEqualsText = `[{"extractor_type":"json_path","extractor_data":{"path":"$.v"},
	"operator_type":"equals","operator_data":{"value":"a{{REF}}b"}}]`

func textCases() map[string]textCase {
	return map[string]textCase{
		"request": {
			step: `"type":"request","data":{"method":"POST","url":"SERVER/orders/{{REF}}","timeout":5000,
				"headers":{"X-Text":"a{{REF}}b","X-Lone":"{{REF}}","X-Raw":"{{{REF}}}"},
				"query_params":{"text":"a{{REF}}b","spaced":" {{REF}} ","raw":"{{{REF}}}","n{{REF}}":"v"},
				"body":{"text":"a{{REF}}b","lone":"{{REF}}","raw":"{{{REF}}}"}}`,
			read: field("response_body_parsed"),
			want: `{"path":"/orders/<nil>","text":"a<nil>b","lone":"<nil>","raw":"<nil>",
				"query":{"text":["a<nil>b"],"spaced":[" <nil> "],"raw":["<nil>"],"n<nil>":["v"]},
				"body":"{\"lone\":\"\\u003cnil\\u003e\",\"raw\":null,\"text\":\"a\\u003cnil\\u003eb\"}"}`,
			wantEmpty: `{"path":"/orders/","text":"ab","lone":"","raw":"",
				"query":{"text":["ab"],"spaced":["  "],"raw":[""],"n":["v"]},
				"body":"{\"lone\":\"\",\"raw\":null,\"text\":\"ab\"}"}`,
		},
		"sse": {
			step: `"type":"sse","data":{"url":"SERVER/sse/{{REF}}","max_events":1,"timeout_ms":5000,
				"headers":{"X-Text":"a{{REF}}b","X-Lone":"{{REF}}","X-Raw":"{{{REF}}}"}},
				"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.text"},
					"operator_type":"equals","operator_data":{"value":"a{{REF}}b"}}],
				"outputs":[{"name":"seen","extractor":{"type":"json_path","path":"$.events[0]"}}]`,
			read: func(t *testing.T, result map[string]any) any {
				t.Helper()
				events, _ := result["events"].([]any)
				require.Len(t, events, 1, "%v", result)
				return []any{events[0], expectedValue(t, result)}
			},
			want: `[{"path":"/sse/<nil>","text":"a<nil>b","lone":"<nil>","raw":"<nil>","query":{},"body":""},"a<nil>b"]`,
		},
		"bash": {
			step: `"type":"bash","data":{"command":"printf '%s|%s|%s' \"$TEXT\" \"$LONE\" \"$RAW\"",
				"env":{"TEXT":"rm -rf /data/{{REF}}","LONE":"{{REF}}","RAW":"{{{REF}}}"}}`,
			read: field("stdout"),
			want: `"rm -rf /data/<nil>|<nil>|null"`,
		},
		"browser": {
			step: `"type":"browser","data":{"base_url":"SERVER","steps":[{"goto":"/page"},
				{"fill":{"label":"Name"},"value":"a{{REF}}b"},{"click":{"role":"button","name":"Show"}},
				{"read":{"css":"#out"},"save_as":"text"},
				{"fill":{"label":"Name"},"value":"{{REF}}"},{"click":{"role":"button","name":"Show"}},
				{"read":{"css":"#out"},"save_as":"lone"},
				{"upload":{"label":"File"},"files":["note"]},{"expect":{"css":"#got"},"contains":"total"},
				{"read":{"css":"#got"},"save_as":"file"}],
				"files":{"note":{"filename":"note.txt","content":"total a{{REF}}b"}}}`,
			read: field("outputs", "values"),
			want: `{"text":"[a<nil>b]","lone":"[<nil>]","file":"total a<nil>b"}`,
		},
		"set_variable": {
			step: `"type":"set_variable","data":{"variables":{"text":"a{{REF}}b","lone":"{{REF}}",
				"raw":"{{{REF}}}","nested":[{"text":"{{REF}}"}]}}`,
			read: field("outputs"),
			want: `{"text":"a<nil>b","lone":"<nil>","raw":null,"nested":[{"text":"<nil>"}]}`,
		},
		"output": {
			step: `"type":"output","data":{"properties":{"text":{"type":"string","value":"a{{REF}}b"},
				"lone":{"value":"{{REF}}"},"raw":{"value":"{{{REF}}}"}}}`,
			read: field("outputs"),
			want: `{"text":"a<nil>b","lone":"<nil>","raw":null}`,
		},
		"assert": {
			step: `"type":"assert","data":{"target":{"v":"a{{REF}}b"}},"assertions":` + valueEqualsText,
			read: func(t *testing.T, result map[string]any) any {
				t.Helper()
				first := result["assertion_results"].([]any)[0].(map[string]any)
				return []any{first["actual"], first["expected"], first["passed"]}
			},
			want: `["a<nil>b","a<nil>b",true]`,
		},
		"webhook_wait": {
			step: `"type":"webhook_wait","data":{"timeout_ms":2000},"assertions":` + valueEqualsText,
			read: field("outputs", "id"),
			want: `"got_<nil>"`, wantEmpty: `"got_no_text"`,
		},
		"webhook_wait expectation": {
			step: `"type":"webhook_wait","assertions":[],"data":{"timeout_ms":2000,"settle_ms":1,
				"expect":[{"name":"one","min":1,"max":1,"assertions":` + valueEqualsText + `}]}`,
			read: func(t *testing.T, result map[string]any) any {
				t.Helper()
				expectations, _ := result["expectations"].([]any)
				require.Len(t, expectations, 1, "%v", result)
				return expectations[0].(map[string]any)["request_ids"]
			},
			want: `["got_<nil>"]`, wantEmpty: `["got_no_text"]`,
		},
		"email_wait": {
			step: `"type":"email_wait","data":{"timeout_ms":2000},"assertions":[{"extractor_type":"json_path",
				"extractor_data":{"path":"$.subject"},"operator_type":"equals","operator_data":{"value":"a{{REF}}b"}}]`,
			read: field("outputs", "subject"),
			want: `"a<nil>b"`,
		},
		"loop items": {
			step: `"type":"loop","data":{"items":["a{{REF}}b","{{REF}}"],"body":{"nodes":[
				{"id":"say","type":"set_variable","data":{"variables":{"v":"{{item}}"}}}],"edges":[]}}`,
			read: field("outputs", "results"),
			want: `[{"say.v":"a<nil>b"},{"say.v":"<nil>"}]`,
		},
		"poll condition": {
			step: `"type":"poll","data":{"max_attempts":1,"interval_ms":1,"body":{"nodes":[
				{"id":"say","type":"set_variable","data":{"variables":{"v":"x"}}}],"edges":[]}},
				"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$['say.v']"},
					"operator_type":"not_equals","operator_data":{"value":"a{{REF}}b"}}]`,
			read: expectedValue,
			want: `"a<nil>b"`,
		},
		"module binding": {
			step: `"type":"module","data":{"flow_id":"received","input_bindings":{"text":"a{{REF}}b",
				"lone":"{{REF}}","raw":"{{{REF}}}","nested":{"text":"{{REF}}"}}}`,
			read:      field("outputs"),
			want:      `{"text":"a<nil>b","lone":"<nil>","raw":null,"nested":{"text":"<nil>"}}`,
			wantEmpty: `{"text":"ab","lone":null,"raw":null,"nested":{"text":""}}`,
		},
	}
}

// received returns its inputs as a called function gets them.
const received = `{"name":"received","nodes":[{"id":"output","type":"output","data":{"properties":{
	"text":{"value":"{{{text}}}"},"lone":{"value":"{{{lone}}}"},
	"raw":{"value":"{{{raw}}}"},"nested":{"value":"{{{nested}}}"}}}}],"edges":[]}`

// optionalFunction returns its optional input, as it is and as text.
const optionalFunction = `{"name":"optional","nodes":[
	{"id":"input","type":"input","data":{"properties":{"nickname":{"type":"string"}}}},
	{"id":"output","type":"output","data":{"properties":{
		"raw":{"value":"{{{input.nickname}}}"},"text":{"value":"{{input.nickname}}"}}}}],
	"edges":[{"id":"e1","source":"input","target":"output","type":"success"}]}`

// runNullFlow runs step after the input step and a request that answers a null
// id, with REF standing for ref.
func runNullFlow(t *testing.T, server, step, ref string, inputs map[string]any) *spi.FlowExecutionResult {
	t.Helper()
	return runNullFlowWithEdges(t, server, strings.ReplaceAll(step, "REF", ref), inputs)
}

// runNullFlowWithEdges is runNullFlow for a step followed by others, which
// edges connect.
func runNullFlowWithEdges(
	t *testing.T, server, step string, inputs map[string]any, edges ...string,
) *spi.FlowExecutionResult {
	t.Helper()
	parsed, err := flow.ParseFromJSONWithOptions(fmt.Appendf(nil, `{"name":"null","nodes":[
		{"id":"input","type":"input","data":{"properties":{
			"nickname":{"type":"string"},"tone":{"type":"string","default":"calm"}}}},
		{"id":"create","type":"request","data":{"method":"GET","url":"%s/create","timeout":5000},
			"assertions":[],"outputs":[{"name":"id","extractor":{"type":"json_path","path":"$.id"}}]},
		{"id":"step",%s}],
		"edges":[{"id":"e1","source":"input","target":"create","type":"success"},
			%s]}`,
		server, strings.ReplaceAll(step, "SERVER", server),
		strings.Join(append(edges, `{"id":"e2","source":"create","target":"step","type":"success"}`), ",")),
		flow.ParseOptions{AllowInputNodes: true, AllowOutputNodes: true, AllowUnknownInitialInputs: true})
	require.NoError(t, err)

	all := map[string]any{"webhook.requests_url": server + "/received", "inbox.messages_url": server + "/received"}
	maps.Copy(all, inputs)
	options := []runner.Option{
		runner.WithContext(spi.WithJobToken(t.Context(), "tok")),
		runner.WithBashEnabled(true),
		runner.WithReferencedFlows(flow.ReferencedFlowRegistry{
			"received": {FlowDefinition: []byte(received)},
			"optional": {FlowDefinition: []byte(optionalFunction)},
		}),
	}
	if strings.Contains(step, `"browser"`) {
		options = append(options, runner.WithBrowsers(browserHost(t)))
	}
	result, err := runner.Run(*parsed, all, options...)
	require.NoError(t, err)
	return result
}

func assertWritten(t *testing.T, want string, written any) {
	t.Helper()
	encoded, err := json.Marshal(written)
	require.NoError(t, err)
	assert.JSONEq(t, want, string(encoded))
}

func TestRun_ANullThatAStepAnsweredReadsAsBeforeInText(t *testing.T) {
	server := nullTarget(t)
	for name, c := range textCases() {
		t.Run(name, func(t *testing.T) {
			result := runNullFlow(t, server.URL, c.step, "create.id", map[string]any{"nickname": "Al"})
			assertWritten(t, c.want, c.read(t, reportedFields(t, result.ExecutionResults["step"])))
		})
	}
}

func TestRun_AnOptionalInputLeftEmptyIsNoTextInEveryStep(t *testing.T) {
	server := nullTarget(t)
	for name, c := range textCases() {
		want := c.wantEmpty
		if want == "" {
			want = strings.ReplaceAll(c.want, ordinaryNull, "")
		}
		for given, inputs := range map[string]map[string]any{"left out": nil, "null": {"nickname": nil}} {
			t.Run(name+" "+given, func(t *testing.T) {
				result := runNullFlow(t, server.URL, c.step, "input.nickname", inputs)
				assertWritten(t, want, c.read(t, reportedFields(t, result.ExecutionResults["step"])))
			})
		}
	}
}

// The body of a loop or a poll reads the flow inputs of the flow around it.
func bodyCases() map[string]textCase {
	const say = `{"nodes":[{"id":"say","type":"set_variable","data":{"variables":{
		"v":"{{nickname}}|{{plain}}|{{item}}"}}}],"edges":[]}`
	return map[string]textCase{
		"loop": {
			step: `"type":"loop","data":{"items":[null],"body":` + say + `}`,
			read: field("outputs", "results"),
			want: `[{"say.v":"NICKNAME|<nil>|<nil>"}]`,
		},
		"poll": {
			step: `"type":"poll","data":{"max_attempts":1,"interval_ms":1,"body":` + say + `},"assertions":[
				{"extractor_type":"json_path","extractor_data":{"path":"$['say.v']"},"operator_type":"not_empty"}]`,
			read: field("outputs", "result"),
			want: `{"say.v":"NICKNAME|<nil>|<nil>"}`,
		},
		"loop in a loop": {
			step: `"type":"loop","data":{"items":[1],"item_var":"outer","body":{"nodes":[
				{"id":"inner","type":"loop","data":{"items":[null],"body":` + say + `}}],"edges":[]}}`,
			read: field("outputs", "results"),
			want: `[{"inner.count":1,"inner.results":[{"say.v":"NICKNAME|<nil>|<nil>"}]}]`,
		},
		"module in a loop": {
			step: `"type":"loop","data":{"items":[null],"body":{"nodes":[{"id":"call","type":"module","data":{
				"flow_id":"received","input_bindings":{"text":"{{nickname}}|{{plain}}|{{item}}","lone":"{{plain}}",
				"raw":"{{{item}}}","nested":{}}}}],"edges":[]}}`,
			read: field("outputs", "results"),
			want: `[{"call.text":"NICKNAME|<nil>|<nil>","call.lone":"<nil>","call.raw":null,"call.nested":{}}]`,
		},
		"item named like the input": {
			step: `"type":"loop","data":{"items":[null],"item_var":"nickname","body":{"nodes":[
				{"id":"say","type":"set_variable","data":{"variables":{"v":"{{nickname}}"}}}],"edges":[]}}`,
			read: field("outputs", "results"),
			want: `[{"say.v":"<nil>"}]`,
		},
		"body step named like the input step": {
			step: `"type":"loop","data":{"items":[1],"body":{"nodes":[
				{"id":"input","type":"set_variable","data":{"variables":{"nickname":"{{{plain}}}"}}},
				{"id":"say","type":"set_variable","data":{"variables":{"v":"{{input.nickname}}"}}}],
				"edges":[{"id":"e","source":"input","target":"say","type":"success"}]}}`,
			read: field("outputs", "results"),
			want: `[{"input.nickname":null,"say.v":"<nil>"}]`,
		},
	}
}

func TestRun_ABodyTellsAnEmptyOptionalInputFromAnyOtherNull(t *testing.T) {
	server := nullTarget(t)
	for name, c := range bodyCases() {
		for text, nickname := range map[string]any{"Al": "Al", "": nil} {
			t.Run(fmt.Sprintf("%s %q", name, text), func(t *testing.T) {
				result := runNullFlow(t, server.URL, c.step, "", map[string]any{
					"nickname": nickname, "plain": nil, "item": nil,
				})
				assertWritten(t, strings.ReplaceAll(c.want, "NICKNAME", text),
					c.read(t, reportedFields(t, result.ExecutionResults["step"])))
			})
		}
	}
}

func TestRun_ABranchSeesAnEmptyOptionalInputAsEmptyAndAnyOtherNullAsText(t *testing.T) {
	server := nullTarget(t)
	const step = `"type":"branch","data":{"target":"{{REF}}","default":"text","cases":[
		{"when":{"extractor_type":"body","operator_type":"empty"},"target":"empty"}]}},
		{"id":"empty","type":"delay","data":{"duration":0}},
		{"id":"text","type":"delay","data":{"duration":0}`
	for ref, want := range map[string]string{"create.id": "text", "input.nickname": "empty"} {
		t.Run(ref, func(t *testing.T) {
			inputs := map[string]any{"nickname": "Al"}
			if ref == "input.nickname" {
				inputs = nil
			}
			result := runNullFlowWithEdges(t, server.URL, strings.ReplaceAll(step, "REF", ref), inputs,
				`{"id":"b1","source":"step","target":"empty","type":"success"}`,
				`{"id":"b2","source":"step","target":"text","type":"success"}`)
			assert.Equal(t, want, result.FinalOutputs["step.matched"])
		})
	}
}

func TestRun_ANullThatAFunctionReturnsIsAnOrdinaryNull(t *testing.T) {
	server := nullTarget(t)
	for name, inputs := range map[string]map[string]any{"left out": nil, "null": {"nickname": nil}} {
		t.Run(name, func(t *testing.T) {
			result := runNullFlowWithEdges(t, server.URL,
				`"type":"module","data":{"flow_id":"optional","input_bindings":{"nickname":"{{input.nickname}}"}}},
				{"id":"copy","type":"set_variable","data":{"variables":{
					"text":"{{input.nickname}}","raw":"{{{input.nickname}}}"}}},
				{"id":"last","type":"set_variable","data":{"variables":{
					"returned":"/orders/{{step.raw}}","returned_text":"/orders/{{step.text}}",
					"copied":"[{{copy.text}}]","copied_raw":"[{{copy.raw}}]","tone":"{{input.tone}}"}}`,
				inputs,
				`{"id":"b1","source":"step","target":"copy","type":"success"}`,
				`{"id":"b2","source":"copy","target":"last","type":"success"}`)
			assertWritten(t, `{"returned":"/orders/<nil>","returned_text":"/orders/","copied":"[]",
				"copied_raw":"[<nil>]","tone":"calm"}`, result.ExecutionResults["last"].GetOutputs())
		})
	}
}

// namesFlow has an input step with another id, a step named input that is no
// input step, and a request that fails once and is retried.
const namesFlow = `{"name":"names","nodes":[
	{"id":"args","type":"input","data":{"properties":{"nickname":{"type":"string"},"address":{"type":"object"}}}},
	{"id":"input","type":"set_variable","data":{"variables":{"nickname":null}}},
	{"id":"send","type":"request","data":{"method":"DELETE","timeout":5000,
		"url":"SERVER/{{args.nickname}}|{{nickname}}|{{input.nickname}}|{{args.address.city}}"},
		"assertions":[{"extractor_type":"status_code","operator_type":"equals","operator_data":{"value":200}}]}],
	"edges":[{"id":"e1","source":"args","target":"input","type":"success"},
		{"id":"e2","source":"input","target":"send","type":"success"}]}`

func TestRun_OnlyTheEmptyInputOfTheInputStepIsNoText(t *testing.T) {
	const call = `{"id":"call","type":"module","data":{"flow_id":"names","input_bindings":{}}}`
	for name, definition := range map[string]string{
		"flow":             namesFlow,
		"function":         `{"name":"caller","nodes":[` + call + `],"edges":[]}`,
		"function in loop": `{"name":"caller","nodes":[{"id":"each","type":"loop","data":{"items":[1],"body":{"nodes":[` + call + `],"edges":[]}}}],"edges":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
				if len(paths) == 1 {
					w.WriteHeader(http.StatusInternalServerError)
				}
			}))
			defer server.Close()
			parsed, err := flow.ParseFromJSONWithOptions([]byte(strings.ReplaceAll(definition, "SERVER", server.URL)),
				flow.ParseOptions{AllowInputNodes: true, AllowUnknownInitialInputs: true})
			require.NoError(t, err)

			result, err := runner.Run(*parsed,
				map[string]any{"nickname": nil, "address": map[string]any{"city": nil}},
				runner.WithMiddleware(runner.Retry(2)),
				runner.WithReferencedFlows(flow.ReferencedFlowRegistry{
					"names": {FlowDefinition: []byte(strings.ReplaceAll(namesFlow, "SERVER", server.URL))},
				}))
			require.NoError(t, err)
			assert.True(t, result.Success)
			assert.Equal(t, []string{"/||<nil>|<nil>", "/||<nil>|<nil>"}, paths)
		})
	}
}

// {{nickname}} reads the flow input, so a step can use it although the input
// step refused the inputs or did not run. Such a run did not fail on the empty
// input before it could be left empty, so its null keeps its text.
func TestRun_ANullFlowInputKeepsItsTextWhenTheInputStepGivesNoValue(t *testing.T) {
	const send = `{"id":"send","type":"request","run_when":"%s","data":{"method":"DELETE","timeout":5000,
		"url":"SERVER/orders/{{nickname}}"}}`
	const input = `{"id":"input","type":"input","data":{"properties":{
		"nickname":{"type":"string"},"seats":{"type":"integer","required":true}}}}`
	for name, c := range map[string]struct {
		definition string
		inputs     map[string]any
		errorCode  string
		want       string
	}{
		"another input is missing": {
			definition: `{"name":"cleanup","nodes":[` + input + `,` + fmt.Sprintf(send, "always") + `],
				"edges":[{"id":"e1","source":"input","target":"send","type":"success"}]}`,
			errorCode: "INPUT_REQUIRED", want: "/orders/<nil>",
		},
		"another input is not valid": {
			definition: `{"name":"cleanup","nodes":[` + input + `,` + fmt.Sprintf(send, "always") + `],
				"edges":[{"id":"e1","source":"input","target":"send","type":"success"}]}`,
			inputs: map[string]any{"seats": "two"}, errorCode: "INPUT_INVALID", want: "/orders/<nil>",
		},
		"a branch goes around the input step": {
			definition: `{"name":"around","nodes":[{"id":"pick","type":"branch","data":{"target":"x","default":"send","cases":[
				{"when":{"extractor_type":"body","operator_type":"empty"},"target":"input"}]}},` +
				input + `,` + fmt.Sprintf(send, "on_success") + `],
				"edges":[{"id":"e1","source":"pick","target":"input","type":"success"},
					{"id":"e2","source":"pick","target":"send","type":"success"}]}`,
			inputs: map[string]any{"seats": 2}, want: "/orders/<nil>",
		},
		"the input step gives its values": {
			definition: `{"name":"cleanup","nodes":[` + input + `,` + fmt.Sprintf(send, "always") + `],
				"edges":[{"id":"e1","source":"input","target":"send","type":"success"}]}`,
			inputs: map[string]any{"seats": 2}, want: "/orders/",
		},
	} {
		t.Run(name, func(t *testing.T) {
			var paths []string
			server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				paths = append(paths, r.URL.Path)
			}))
			defer server.Close()
			parsed, err := flow.ParseFromJSONWithOptions([]byte(strings.ReplaceAll(c.definition, "SERVER", server.URL)),
				flow.ParseOptions{AllowInputNodes: true, AllowUnknownInitialInputs: true})
			require.NoError(t, err)
			inputs := map[string]any{"nickname": nil}
			maps.Copy(inputs, c.inputs)

			_, err = runner.Run(*parsed, inputs)
			if c.errorCode == "" {
				require.NoError(t, err)
			} else {
				assert.Equal(t, c.errorCode, spi.ErrorCode(err))
			}
			assert.Equal(t, []string{c.want}, paths)
		})
	}
}
