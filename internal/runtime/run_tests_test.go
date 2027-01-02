//nolint:testpackage // white-box: drives the unexported job executor
package runtime

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
)

// testsControlPlane runs the tests of a job: batch is its answer to a start and a read.
type testsControlPlane struct {
	batch  string
	reject bool // a heartbeat answers rejected once the tests started
	// refuse answers the calls for tests with this method with status and code instead.
	refuse, code string
	status       int

	mu      sync.Mutex
	calls   []string
	steps   []string // the paths that the request steps of the job called
	results map[string]map[string]any
}

func (c *testsControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case strings.Contains(r.URL.Path, "/tests/"):
		c.calls = append(c.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Job-Token"))
		if r.Method == c.refuse {
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(`{"errors":[{"code":"` + c.code + `","message":"no"}]}`))
			return
		}
		_, _ = w.Write([]byte(c.batch))
	case strings.HasPrefix(r.URL.Path, "/step/"):
		c.steps = append(c.steps, r.URL.Path)
	case strings.HasSuffix(r.URL.Path, "/heartbeat"):
		var body struct {
			JobIDs []uuid.UUID `json:"job_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		status := "active"
		if len(c.calls) > 0 && c.reject {
			status = "rejected"
		}
		results := []map[string]any{}
		for _, id := range body.JobIDs {
			results = append(results, map[string]any{"job_id": id, "status": status})
		}
		_ = json.NewEncoder(w).Encode(results)
	case strings.HasSuffix(r.URL.Path, "/events"):
		var body struct {
			Events []reportedEvent `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		for _, event := range body.Events {
			if id, _ := event.Payload["nodeId"].(string); event.Type != "node.started" && id != "" {
				c.results[id], _ = event.Payload["result"].(map[string]any)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"last_accepted_sequence": body.Events[len(body.Events)-1].Sequence,
		})
	default:
		w.WriteHeader(http.StatusNoContent)
	}
}

// runJobWithTests runs nodes as a one-shot job, as the CLI and a Cloud worker do.
func runJobWithTests(t *testing.T, plane *testsControlPlane, nodes, edges string) (Outcome, error) {
	t.Helper()
	plane.results = map[string]map[string]any{}
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	job := &controlplane.ClaimedJob{
		JobID: uuid.New(), ExecutionID: uuid.New(),
		FlowDefinition: json.RawMessage(
			`{"name":"deploy","version":"1.0","nodes":[` + nodes + `],"edges":[` + edges + `]}`),
		Inputs: map[string]any{"run_tests.url": server.URL + "/runner/jobs/job/tests", "server": server.URL},
	}
	config := testConfig(server.URL)
	config.HeartbeatInterval = 50 * time.Millisecond
	return RunOne(t.Context(), config, "job-token", uuid.New(), job, nil)
}

const testsStep = `{"id":"tests","type":"run_tests","display_name":"Run tests","data":{"tags":["anchor"]},
	"assertions":[{"extractor_type":"json_path","extractor_data":{"path":"$.total"},
		"operator_type":"equals","operator_data":{"value":1}}],
	"outputs":[{"name":"first","extractor":{"type":"json_path","path":"$.tests[0].flow_name"}}]}`

func TestAJobRunsTestsAndUsesTheirOutputs(t *testing.T) {
	plane := &testsControlPlane{batch: `{"node_id":"tests","status":"passed","total":1,"passed":1,"failed":0,
		"tests":[{"flow_id":"f","flow_name":"Login","workspace_id":"ws","status":"passed"}]}`}
	outcome, err := runJobWithTests(t, plane, testsStep+`,
		{"id":"note","type":"set_variable","display_name":"Note","data":{"variables":{
			"text":"{{tests.passed}} of {{tests.total}}: {{tests.tests.0.flow_name}} {{tests.first}}"}}}`,
		`{"id":"e","source":"tests","target":"note","type":"success"}`)
	require.NoError(t, err)
	assert.Equal(t, "completed", outcome.Status)
	assert.Equal(t, []string{"PUT /runner/jobs/job/tests/tests job-token"}, plane.calls)
	outputs, _ := plane.results["note"]["outputs"].(map[string]any)
	assert.Equal(t, "1 of 1: Login Login", outputs["text"])
}

func TestAJobThatIsTakenAwayStopsItsTests(t *testing.T) {
	plane := &testsControlPlane{
		batch:  `{"node_id":"tests","status":"running","total":1,"passed":0,"failed":0,"tests":[]}`,
		reject: true,
	}
	started := time.Now()
	_, err := runJobWithTests(t, plane, testsStep, "")
	require.ErrorIs(t, err, errLeaseRejected)
	assert.Less(t, time.Since(started), 5*time.Second)
	require.NotEmpty(t, plane.calls)
	assert.Equal(t, "DELETE /runner/jobs/job/tests/tests job-token", plane.calls[len(plane.calls)-1])
}

// The calls for tests learn before the heartbeat that a run is over. Steps that clean up or roll
// back after a failure must then not run: nothing failed.
func TestARunThatEchopointEndedRunsNoStepAfterItsTests(t *testing.T) {
	const batch = `{"node_id":"tests","status":"running","total":1,"passed":0,"failed":0,"tests":[]}`
	request := func(id string) string {
		return `{"id":"` + id + `","type":"request","display_name":"` + id + `","run_when":"always",
			"data":{"method":"POST","url":"{{server}}/step/` + id + `"}}`
	}
	nodes := testsStep + "," + request("undo") + "," + request("clean")
	const edges = `{"id":"f","source":"tests","target":"undo","type":"failure"}`
	alwaysTests := strings.Replace(testsStep, `"type":"run_tests"`, `"type":"run_tests","run_when":"always"`, 1)
	alwaysNodes := alwaysTests + "," + request("clean")
	const alwaysEdges = `{"id":"s","source":"tests","target":"clean","type":"success"}`

	tests := []struct {
		name, refuse, code string
		status             int
		nodes, edges       string
		over               bool
		steps              []string
	}{
		{"a read", "GET", "INVALID_JOB_TOKEN", http.StatusUnauthorized, nodes, edges, true, nil},
		{"the start", "PUT", "INVALID_JOB_TOKEN", http.StatusUnauthorized, nodes, edges, true, nil},
		{"a job that is gone", "PUT", "RUNNER_JOB_NOT_FOUND", http.StatusNotFound, nodes, edges, true, nil},
		{"a cleanup step", "PUT", "INVALID_JOB_TOKEN", http.StatusUnauthorized, alwaysNodes, alwaysEdges, true, nil},
		// The same flows while the run goes on.
		{"a refusal", "PUT", "TESTS_LIMIT", http.StatusConflict, nodes, edges, false,
			[]string{"/step/undo", "/step/clean"}},
		{"a refusal of a cleanup step", "PUT", "TESTS_LIMIT", http.StatusConflict, alwaysNodes, alwaysEdges, false,
			[]string{"/step/clean"}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			plane := &testsControlPlane{batch: batch, refuse: test.refuse, code: test.code, status: test.status}
			_, err := runJobWithTests(t, plane, test.nodes, test.edges)
			if test.over {
				require.ErrorIs(t, err, errLeaseRejected)
			} else {
				require.NoError(t, err)
			}
			assert.ElementsMatch(t, test.steps, plane.steps)
			assert.Equal(t, test.refuse, strings.Fields(plane.calls[len(plane.calls)-1])[0], "no later call")
		})
	}
}

// Echopoint knows a step by its id at the top level, and two passes of a loop would be one step.
func TestTestsRunOnlyAtTheTopLevelOfAFlow(t *testing.T) {
	plane := &testsControlPlane{batch: `{"status":"passed","total":1,"passed":1}`}
	_, err := runJobWithTests(t, plane, `{"id":"loop","type":"loop","display_name":"Loop","data":{"items":[1],
		"body":{"name":"body","version":"1.0","nodes":[`+testsStep+`],"edges":[]}}}`, "")
	require.NoError(t, err)
	assert.Empty(t, plane.calls)
	message, _ := plane.results["loop"]["error_message"].(string)
	assert.Contains(t, message, "at the top level of its flow")
}
