package engine_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

// requestWithID is an on_success request node that publishes the response's
// id as "id".
func requestWithID(id, url string) string {
	return `{
		"id": "` + id + `",
		"display_name": "` + id + `",
		"type": "request",
		"data": {"method": "GET", "url": "` + url + `", "timeout": 1000},
		"assertions": [{
			"extractor_type": "status_code",
			"extractor_data": {},
			"operator_type": "equals",
			"operator_data": {"value": 200}
		}],
		"outputs": [{"name": "id", "extractor": {"type": "json_path", "path": "$.id"}}]
	}`
}

func TestSkipMessage_OneFailedPredecessor_NamesIt(t *testing.T) {
	server, _ := failingPathServer(t, "/a")
	result := runFailureEdgeFlow(t,
		[]string{
			requestNode("a", "", "GET", server.URL+"/a"),
			requestNode("after", "", "GET", server.URL+"/after"),
		},
		[]string{edgeJSON("a", "after", "success")},
	)

	reason, message := skipReasonOf(t, result.ExecutionResults["after"])
	assert.Equal(t, "dependency_failed", reason)
	assert.Equal(t, `Skipped because step "a" failed`, message)
}

func TestSkipMessage_JoinBelowTwoFailedSteps_NamesBoth(t *testing.T) {
	server, _ := failingPathServer(t, "/a", "/b")
	result := runFailureEdgeFlow(t,
		[]string{
			requestNode("a", "", "GET", server.URL+"/a"),
			requestNode("b", "", "GET", server.URL+"/b"),
			requestNode("join", "", "GET", server.URL+"/join"),
			requestNode("below", "", "GET", server.URL+"/below"),
		},
		[]string{
			edgeJSON("a", "join", "success"),
			edgeJSON("b", "join", "success"),
			edgeJSON("join", "below", "success"),
		},
	)

	for _, id := range []string{"join", "below"} {
		reason, message := skipReasonOf(t, result.ExecutionResults[id])
		assert.Equal(t, "dependency_failed", reason, id)
		assert.Equal(t, `Skipped because steps "a" and "b" failed`, message, id)
	}
}

// A skip message names at most three failed steps. Each skipped node copies
// its predecessors' causes, so an uncapped list would grow with failed steps
// times skipped steps, in memory and in the results sent to the API.
func TestSkipMessage_WideJoin_NamesThreeFailedStepsAndOthers(t *testing.T) {
	const failedCount, chainLength = 40, 40
	paths := make([]string, failedCount)
	for i := range paths {
		paths[i] = fmt.Sprintf("/f%02d", i)
	}
	server, _ := failingPathServer(t, paths...)

	var nodes, edges []string
	for i := range failedCount {
		id := fmt.Sprintf("f%02d", i)
		nodes = append(nodes, requestNode(id, "", "GET", server.URL+"/"+id))
		edges = append(edges, edgeJSON(id, "c00", "success"))
	}
	for i := range chainLength {
		id := fmt.Sprintf("c%02d", i)
		nodes = append(nodes, requestNode(id, "", "GET", server.URL+"/"+id))
		if i > 0 {
			edges = append(edges, edgeJSON(fmt.Sprintf("c%02d", i-1), id, "success"))
		}
	}
	result := runFailureEdgeFlow(t, nodes, edges)

	want := `Skipped because steps "f00", "f01", "f02" and others failed`
	for i := range chainLength {
		id := fmt.Sprintf("c%02d", i)
		reason, message := skipReasonOf(t, result.ExecutionResults[id])
		assert.Equal(t, "dependency_failed", reason, id)
		assert.Equal(t, want, message, id)
	}
}

// Two paths below the same failed steps name each step once, and "others"
// appears only when more steps failed than the message names.
func TestSkipMessage_DiamondBelowSharedFailures_CountsEachStepOnce(t *testing.T) {
	server, _ := failingPathServer(t, "/a", "/b", "/c", "/d")
	nodes := []string{
		requestNode("a", "", "GET", server.URL+"/a"),
		requestNode("b", "", "GET", server.URL+"/b"),
		requestNode("c", "", "GET", server.URL+"/c"),
		requestNode("d", "", "GET", server.URL+"/d"),
		requestNode("ab1", "", "GET", server.URL+"/ab1"),
		requestNode("ab2", "", "GET", server.URL+"/ab2"),
		requestNode("below-ab", "", "GET", server.URL+"/below-ab"),
		requestNode("abc", "", "GET", server.URL+"/abc"),
		requestNode("abcd", "", "GET", server.URL+"/abcd"),
		requestNode("below-all", "", "GET", server.URL+"/below-all"),
	}
	edges := []string{
		edgeJSON("a", "ab1", "success"), edgeJSON("b", "ab1", "success"),
		edgeJSON("a", "ab2", "success"), edgeJSON("b", "ab2", "success"),
		edgeJSON("ab1", "below-ab", "success"), edgeJSON("ab2", "below-ab", "success"),
		edgeJSON("a", "abc", "success"), edgeJSON("b", "abc", "success"), edgeJSON("c", "abc", "success"),
		edgeJSON("a", "abcd", "success"), edgeJSON("b", "abcd", "success"),
		edgeJSON("c", "abcd", "success"), edgeJSON("d", "abcd", "success"),
		edgeJSON("abc", "below-all", "success"), edgeJSON("abcd", "below-all", "success"),
	}
	result := runFailureEdgeFlow(t, nodes, edges)

	for id, want := range map[string]string{
		"below-ab":  `Skipped because steps "a" and "b" failed`,
		"abc":       `Skipped because steps "a", "b" and "c" failed`,
		"abcd":      `Skipped because steps "a", "b", "c" and others failed`,
		"below-all": `Skipped because steps "a", "b", "c" and others failed`,
	} {
		_, message := skipReasonOf(t, result.ExecutionResults[id])
		assert.Equal(t, want, message, id)
	}
}

// A handler that runs because a step failed, and reads a step that the same
// failure skipped, is skipped for the input it reads, not "because the step
// failed": that failure is the reason it was meant to run.
func TestSkipMessage_HandlerReadingAStepSkippedByTheFailure_NamesTheSkippedStep(t *testing.T) {
	server, calls := failingPathServer(t, "/create")
	result := runFailureEdgeFlow(t,
		[]string{
			requestWithID("create", server.URL+"/create"),
			requestWithID("lookup", server.URL+"/lookup"),
			requestNode("undo", "always", "DELETE", server.URL+"/things/{{lookup.id}}"),
		},
		[]string{
			edgeJSON("create", "lookup", "success"),
			edgeJSON("create", "undo", "failure"),
		},
	)

	assert.Equal(t, []string{"GET /create"}, calls.all())
	reason, message := skipReasonOf(t, result.ExecutionResults["undo"])
	assert.Equal(t, "dependency_skipped", reason)
	assert.Equal(t, `Skipped because it reads step "lookup", which was skipped because step "create" failed`, message)
}

// An on_success step below the failure keeps naming the failed step, even when
// the input it lacks comes from a step that the failure skipped.
func TestSkipMessage_OnSuccessStepReadingAStepSkippedByAFailure_NamesTheFailedStep(t *testing.T) {
	server, _ := failingPathServer(t, "/create")
	result := runFailureEdgeFlow(t,
		[]string{
			requestWithID("create", server.URL+"/create"),
			requestWithID("lookup", server.URL+"/lookup"),
			requestNode("use", "", "GET", server.URL+"/use/{{lookup.id}}"),
		},
		[]string{
			edgeJSON("create", "lookup", "success"),
			edgeJSON("lookup", "use", "success"),
		},
	)

	reason, message := skipReasonOf(t, result.ExecutionResults["use"])
	assert.Equal(t, "dependency_failed", reason)
	assert.Equal(t, `Skipped because step "create" failed`, message)
}
