package engine_test

import (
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
