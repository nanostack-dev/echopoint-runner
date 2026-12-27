package node_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// brokenShop has a button whose script fails, one whose script fails 0.4 s later, one that
// causes 60 different errors, and a link.
func brokenShop(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>All teas</title><h1>All teas</h1><a href="/green">Green tea</a>
			<button id="pay">Pay</button><button id="later">Later</button><button id="many">Many</button><script>
			function total(cart) { return cart.sum }
			pay.onclick = () => { total(null) };
			later.onclick = () => setTimeout(() => total(null), 400);
			many.onclick = () => { for (let i = 0; i < 60; i++) setTimeout(() => { throw new Error("number " + i) }) };
			</script>`))
	})
	mux.HandleFunc("/green", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Green tea</title><h1>Green tea</h1>`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

const (
	payError  = "TypeError: Cannot read properties of null (reading 'sum')"
	clickPay  = `{"goto":"/"},{"click":{"role":"button","name":"Pay"}}`
	later     = `{"goto":"/"},{"click":{"role":"button","name":"Later"}},`
	expectTea = `,{"expect":{"role":"heading","name":"All teas"}}`
)

func reportedPageErrors(t *testing.T, result *node.BrowserExecutionResult) []steps.PageError {
	t.Helper()
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	var fields struct {
		PageErrors []steps.PageError `json:"page_errors"`
	}
	require.NoError(t, json.Unmarshal(encoded, &fields))
	return fields.PageErrors
}

func TestBrowserNode_FailsOnErrorsOfThePage(t *testing.T) {
	host, server := browserHost(t), brokenShop(t)
	const on = `"fail_on_page_errors":true,`
	for name, tt := range map[string]struct {
		setting, steps, code string
		messages             []string
		step                 int // that fails
	}{
		"without the setting": {"", clickPay + expectTea, "", nil, 0},
		"false":               {`"fail_on_page_errors":false,`, clickPay + expectTea, "", nil, 0},
		"allowed, with a value of the flow": {`"fail_on_page_errors":{"allow":[{"contains":"reading '{{field}}'"}]},`,
			clickPay + expectTea, "", nil, 0},
		"true": {on, clickPay + expectTea, "BROWSER_PAGE_ERROR", []string{payError, "allow in fail_on_page_errors"}, 1},
		"another one is allowed": {`"fail_on_page_errors":{"allow":["TypeError: x is null"]},`, clickPay + expectTea,
			"BROWSER_PAGE_ERROR", []string{payError}, 1},
		// A step that fails for a reason of its own has both in its message.
		"beside a check that fails": {on, later + `{"expect":{"role":"heading","name":"Paid"},"timeout_ms":1500}` + expectTea,
			"BROWSER_EXPECTATION_FAILED", []string{"Paid", payError}, 2},
		"beside a click that fails": {on, later + `{"click":{"role":"button","name":"Refund"},"timeout_ms":1500}` + expectTea,
			"BROWSER_PAGE_ERROR", []string{"Refund", payError}, 2},
		"beside the end of the time": {`"timeout_ms":3000,` + on,
			later + `{"click":{"role":"button","name":"Refund"},"timeout_ms":60000}` + expectTea,
			"BROWSER_TIMEOUT", []string{payError}, 2},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"`+server.URL+`",`+tt.setting+
				`"steps":[`+tt.steps+`]}`, map[string]any{"field": "sum"})
			assert.Equal(t, tt.code, spi.ErrorCode(err))
			found := reportedPageErrors(t, result)
			if tt.code == "" {
				require.NoError(t, err)
				assert.Empty(t, found)
				return
			}
			for _, message := range tt.messages {
				require.ErrorContains(t, err, message)
			}
			assert.Equal(t, tt.code, *result.ErrorCode)
			assert.Equal(t, steps.Failed, result.Steps[tt.step].Status)
			assert.Equal(t, steps.NotRun, result.Steps[tt.step+1].Status)
			require.Len(t, found, 1)
			assert.Equal(t, tt.step, found[0].Step)
			assert.Equal(t, payError, found[0].Message)
			assert.Equal(t, 1, found[0].Times)
			assert.Equal(t, server.URL+"/", found[0].URL)
			assert.Positive(t, found[0].Line)
			assert.Contains(t, found[0].Stack, "at total")
		})
	}
}

// A page can fail in a hundred ways at once, and the result travels in one event.
func TestBrowserNode_KeepsTheStacksOfTheFirstPageErrors(t *testing.T) {
	host, server := browserHost(t), brokenShop(t)
	result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"`+server.URL+`","fail_on_page_errors":true,
		"steps":[{"goto":"/"},{"click":{"role":"button","name":"Many"}},{"expect":{"text":"nothing"},"timeout_ms":1000}]}`, nil)
	require.Error(t, err)
	found := reportedPageErrors(t, result)
	require.Len(t, found, 50)
	require.Len(t, result.Steps[1].Warnings, 1)
	assert.Contains(t, result.Steps[1].Warnings[0], "10 page errors")
	for i, e := range found {
		assert.Equal(t, fmt.Sprintf("Error: number %d", i), e.Message)
		assert.Equal(t, i < 10, e.Stack != "", "the stack of error %d", i)
	}
}

func TestBrowserNode_GoesBackAndForward(t *testing.T) {
	host, server := browserHost(t), brokenShop(t)
	result, err := runBrowserNode(t.Context(), t, host, `{"base_url":"`+server.URL+`","steps":[
		{"goto":"/"},{"click":{"role":"link","name":"Green tea"}},{"expect":{"role":"heading","name":"Green tea"}},
		{"go":"back"},{"expect":{"role":"heading","name":"All teas"}},
		{"go":"forward"},{"expect":{"role":"heading","name":"Green tea"}}]}`, nil)
	require.NoError(t, err)
	assert.Equal(t, server.URL+"/green", result.FinalURL)

	_, err = runBrowserNode(t.Context(), t, host, `{"steps":[{"goto":"`+server.URL+`"},{"go":"back"}]}`, nil)
	assert.Equal(t, "BROWSER_STEP_FAILED", spi.ErrorCode(err))
	require.ErrorContains(t, err, "step 2")
}
