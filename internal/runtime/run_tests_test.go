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

	mu      sync.Mutex
	calls   []string
	results map[string]map[string]any
}

func (c *testsControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case strings.Contains(r.URL.Path, "/tests/"):
		c.calls = append(c.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("X-Job-Token"))
		_, _ = w.Write([]byte(c.batch))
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
		Inputs: map[string]any{"run_tests.url": server.URL + "/runner/jobs/job/tests"},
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
