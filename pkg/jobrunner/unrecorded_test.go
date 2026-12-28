package jobrunner_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/jobrunner"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// discardServer is a control plane that knows heartbeats and discards only.
type discardServer struct {
	jobID uuid.UUID
	// discard answers discard number n, from 1. Nil answers 204.
	discard func(w http.ResponseWriter, n int)
	// lease is the status of every heartbeat.
	lease string
	// heartbeat answers every heartbeat in place of lease.
	heartbeat http.HandlerFunc

	mu         sync.Mutex
	heartbeats int
	discards   int
	other      []string
	body       string
	token      string
}

func (s *discardServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "POST /runner/jobs/heartbeat":
		s.heartbeats++
		if s.heartbeat != nil {
			s.heartbeat(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"job_id": s.jobID, "status": s.lease}})
	case "POST /runner/jobs/" + s.jobID.String() + "/discard":
		s.discards++
		body, _ := io.ReadAll(r.Body)
		s.body, s.token = string(body), r.Header.Get("X-Job-Token")
		if s.discard != nil {
			s.discard(w, s.discards)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		s.other = append(s.other, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusConflict)
	}
}

func (s *discardServer) run(
	ctx context.Context, t *testing.T, job jobrunner.Job, change ...func(*jobrunner.Config),
) (jobrunner.Result, error) {
	t.Helper()
	if s.lease == "" {
		s.lease = "renewed"
	}
	s.jobID = uuid.New()
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	config := jobrunner.Config{
		BaseURL: server.URL, JobToken: "one-job-token", RunnerID: "ephemeral-test",
		BootID: uuid.New(), Heartbeat: 10 * time.Millisecond, Unrecorded: true,
	}
	for _, apply := range change {
		apply(&config)
	}
	client, err := jobrunner.NewClient(config)
	require.NoError(t, err)
	job.JobID, job.ExecutionID, job.FlowID = s.jobID, uuid.New(), uuid.New()
	return client.Run(ctx, job)
}

func waitFlow(milliseconds string) json.RawMessage {
	return json.RawMessage(`{"version":"1.0","name":"t","nodes":[` +
		`{"id":"wait","type":"delay","data":{"duration":` + milliseconds + `}}],"edges":[]}`)
}

func TestAnUnrecordedJobSendsHeartbeatsAndOneDiscardOnly(t *testing.T) {
	server := &discardServer{}
	result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: waitFlow("80")})

	require.NoError(t, err)
	require.NoError(t, result.DiscardError)
	assert.Equal(t, "completed", result.Status)
	assert.True(t, result.Execution.Success)
	assert.Contains(t, result.Execution.ExecutionResults, "wait")
	assert.Positive(t, server.heartbeats)
	assert.Equal(t, 1, server.discards)
	assert.Empty(t, server.other)
	assert.Empty(t, server.body)
	assert.Equal(t, "one-job-token", server.token)
}

func TestAnUnrecordedJobIsDiscardedHoweverItEnds(t *testing.T) {
	t.Run("the definition does not parse", func(t *testing.T) {
		server := &discardServer{}
		result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: json.RawMessage(`{"nodes":3}`)})
		require.NoError(t, err)
		assert.Equal(t, "failed", result.Status)
		require.NotNil(t, result.ErrorMessage)
		assert.Contains(t, *result.ErrorMessage, "parse flow definition")
		assert.Equal(t, 1, server.discards)
		assert.Empty(t, server.other)
	})
	t.Run("cancelled", func(t *testing.T) {
		server := &discardServer{}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(50*time.Millisecond, cancel)
		result, err := server.run(ctx, t, jobrunner.Job{FlowDefinition: waitFlow("60000")})
		require.NoError(t, err)
		assert.Equal(t, "failed", result.Status)
		require.NoError(t, result.DiscardError)
		assert.Equal(t, 1, server.discards)
	})
	t.Run("the time is over", func(t *testing.T) {
		server := &discardServer{}
		ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		result, err := server.run(ctx, t, jobrunner.Job{FlowDefinition: waitFlow("60000")})
		require.NoError(t, err)
		assert.Equal(t, "failed", result.Status)
		assert.Equal(t, 1, server.discards)
	})
	t.Run("the lease is lost", func(t *testing.T) {
		server := &discardServer{lease: "rejected"}
		result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: waitFlow("60000")})
		require.Error(t, err)
		assert.Equal(t, "failed", result.Status)
		assert.Equal(t, 1, server.discards)
	})
}

// Echopoint deletes the run that it ends, so the heartbeat finds no job.
func TestAnUnrecordedJobStopsWhenEchopointNoLongerKnowsIt(t *testing.T) {
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	gone := answer(http.StatusNotFound, `{"errors":[{"code":"CLOUD_JOB_PAYLOAD_NOT_FOUND","message":"no"}]}`)
	for name, heartbeat := range map[string]http.HandlerFunc{
		"the run is gone":           gone,
		"the token is not known":    answer(http.StatusUnauthorized, `{"errors":[{"code":"INVALID_JOB_TOKEN"}]}`),
		"a 401 without an API code": answer(http.StatusUnauthorized, ""),
	} {
		t.Run(name, func(t *testing.T) {
			server := &discardServer{heartbeat: heartbeat}
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			result, err := server.run(ctx, t, jobrunner.Job{FlowDefinition: waitFlow("60000")})
			require.ErrorContains(t, err, "lease was rejected")
			assert.Equal(t, "failed", result.Status)
			assert.Equal(t, 1, server.heartbeats)
			assert.Equal(t, 1, server.discards)
		})
	}
	for name, heartbeat := range map[string]http.HandlerFunc{
		"a 404 of the edge": answer(http.StatusNotFound, "not found"),
		"a redeploy":        answer(http.StatusServiceUnavailable, ""),
	} {
		t.Run(name+" does not stop it", func(t *testing.T) {
			server := &discardServer{heartbeat: heartbeat}
			result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: waitFlow("80")})
			require.NoError(t, err)
			assert.Equal(t, "completed", result.Status)
			assert.Greater(t, server.heartbeats, 1)
		})
	}
	t.Run("a recorded job goes on", func(t *testing.T) {
		server := &discardServer{heartbeat: gone}
		result, _ := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: waitFlow("80")},
			func(config *jobrunner.Config) { config.Unrecorded = false })
		require.NotNil(t, result.Execution)
		assert.True(t, result.Execution.Success)
		assert.Greater(t, server.heartbeats, 1)
	})
}

func TestTheDiscardOfAnUnrecordedJob(t *testing.T) {
	answer := func(status int, code string) func(http.ResponseWriter, int) {
		return func(w http.ResponseWriter, _ int) {
			w.WriteHeader(status)
			if code != "" {
				_, _ = w.Write([]byte(`{"errors":[{"code":"` + code + `","message":"no"}]}`))
			}
		}
	}
	for name, tc := range map[string]struct {
		discard  func(http.ResponseWriter, int)
		failure  string
		discards int
	}{
		"gone already": {answer(http.StatusNotFound, "RUNNER_JOB_NOT_FOUND"), "", 1},
		"recorded run": {answer(http.StatusConflict, "RUN_IS_RECORDED"), "RUN_IS_RECORDED", 1},
		"a redeploy": {func(w http.ResponseWriter, n int) {
			if n < 3 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}, "", 3},
	} {
		t.Run(name, func(t *testing.T) {
			server := &discardServer{discard: tc.discard}
			result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: waitFlow("1")})
			require.NoError(t, err)
			assert.Equal(t, "completed", result.Status, "the discard does not change what the test found")
			assert.Equal(t, tc.discards, server.discards)
			if tc.failure == "" {
				require.NoError(t, result.DiscardError)
				return
			}
			require.ErrorContains(t, result.DiscardError, tc.failure)
		})
	}
}

// The function has values of its own, which win over those of its caller. Without
// the replacement there, a run that looks local would call dev.
func TestAReplacedInputReachesAFunctionAndStaysMasked(t *testing.T) {
	const secret = "my-local-password"
	var mu sync.Mutex
	var passwords []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		passwords = append(passwords, r.Header.Get("X-Password"))
		_, _ = w.Write([]byte(`{"echo":"` + r.Header.Get("X-Password") + `"}`))
	}))
	defer target.Close()

	const function = "0190b9f0-0000-7000-8000-000000000001"
	request := `{"id":"call","type":"request","data":{"method":"GET","url":"{{appUrl}}/x",` +
		`"headers":{"X-Password":"{{password}}"}}}`
	job := jobrunner.Job{
		FlowDefinition: json.RawMessage(`{"version":"1.0","name":"t","nodes":[` + request + `,` +
			`{"id":"sub","type":"module","data":{"flow_id":"` + function + `"}}],` +
			`"edges":[{"id":"e","source":"call","target":"sub","type":"success"}]}`),
		Inputs: map[string]any{"appUrl": "http://127.0.0.1:1", "password": "dev-password"},
		ReferencedFlows: flow.ReferencedFlowRegistry{function: {
			FlowDefinition:  json.RawMessage(`{"version":"1.0","name":"f","nodes":[` + request + `],"edges":[]}`),
			InputOverrides:  map[string]any{"appUrl": "http://127.0.0.1:1", "password": "dev-password"},
			SecretInputKeys: []string{"password"},
		}},
	}
	job.ReplaceInputs(map[string]any{"appUrl": target.URL, "password": secret}, nil)

	result, err := (&discardServer{}).run(t.Context(), t, job)
	require.NoError(t, err)
	require.Equal(t, "completed", result.Status, "%v", result.ErrorMessage)
	assert.Equal(t, []string{secret, secret}, passwords)
	encoded, err := json.Marshal(result.Execution)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), secret)
	assert.Contains(t, string(encoded), "***")
}

// The environment gives a secret as text and keeps its own secret in other values
// too, for example in the address of the database.
func TestAReplacedSecretIsMaskedInEveryForm(t *testing.T) {
	const function = "0190b9f0-0000-7000-8000-000000000001"
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"db":"` + r.Header.Get("X-Db") + `","other":"function-dev-pass"}`))
	}))
	defer target.Close()
	job := jobrunner.Job{
		FlowDefinition: json.RawMessage(`{"version":"1.0","name":"t","edges":[],"nodes":[` +
			`{"id":"call","type":"request","data":{"method":"POST","url":"` + target.URL + `",` +
			`"headers":{"X-Db":"{{dbUrl}}"},"body":{"pin":"{{pin}}","password":"{{dbPassword}}"}}}]}`),
		Inputs: map[string]any{
			"dbUrl": "postgres://u:dev-real-pass@db/x", "dbPassword": "dev-real-pass", "pin": "1111",
		},
		SecretInputKeys: []string{"pin", "dbPassword"},
		ReferencedFlows: flow.ReferencedFlowRegistry{function: {
			FlowDefinition: json.RawMessage(`{"version":"1.0","name":"f","nodes":[],"edges":[]}`),
			InputOverrides: map[string]any{"dbPassword": "function-dev-pass"},
		}},
	}
	job.ReplaceInputs(map[string]any{"pin": int64(48291734), "dbPassword": "mine-local"}, nil)
	assert.Equal(t, "48291734", job.Inputs["pin"])

	result, err := (&discardServer{}).run(t.Context(), t, job)
	require.NoError(t, err)
	require.Equal(t, "completed", result.Status, "%v", result.ErrorMessage)
	encoded, err := json.Marshal(result.Execution)
	require.NoError(t, err)
	for _, secret := range []string{"48291734", "mine-local", "dev-real-pass", "function-dev-pass"} {
		assert.NotContains(t, string(encoded), secret)
	}
	assert.Contains(t, string(encoded), "postgres://u:***@db/x")
}

func TestDiscardEndsAJobThatDoesNotRun(t *testing.T) {
	server := &discardServer{jobID: uuid.New()}
	httpServer := httptest.NewServer(server)
	defer httpServer.Close()
	client, err := jobrunner.NewClient(jobrunner.Config{
		BaseURL: httpServer.URL, JobToken: "one-job-token", RunnerID: "r", BootID: uuid.New(), Unrecorded: true,
	})
	require.NoError(t, err)
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	require.NoError(t, client.Discard(ended, jobrunner.Job{JobID: server.jobID}))
	assert.Equal(t, 1, server.discards)
	assert.Equal(t, "one-job-token", server.token)
	assert.Zero(t, server.heartbeats)
}

type keptVideos struct{ nodes []string }

type keptDownloads struct{ contents []string }

func (k *keptDownloads) SaveBrowserDownload(_ context.Context, _ string, _ int, content io.Reader) error {
	got, err := io.ReadAll(content)
	k.contents = append(k.contents, string(got))
	return err
}

func (k *keptVideos) SaveBrowserVideo(_ context.Context, nodeID string, _ node.BrowserVideoFile) error {
	k.nodes = append(k.nodes, nodeID)
	return nil
}

func TestTheVideoAndTheDownloadOfAnUnrecordedJobStayWithTheCaller(t *testing.T) {
	browsers, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		MaxConcurrent: 1, Network: node.BrowserNetworkPrivate,
	})
	if err != nil && os.Getenv("CI") == "" {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<a download='a.txt' href='data:,hello'>Get</a>"))
	}))
	defer page.Close()
	server, videos, downloads := &discardServer{}, &keptVideos{}, &keptDownloads{}
	result, err := server.run(t.Context(), t, jobrunner.Job{FlowDefinition: json.RawMessage(
		`{"version":"1.0","name":"t","edges":[],"nodes":[{"id":"ui","type":"browser","display_name":"Page",` +
			`"data":{"video":true,"steps":[{"goto":"` + page.URL + `"},{"click":{"text":"Get"},"downloads":"a"}]},"assertions":[],"outputs":[]}]}`,
	)}, func(config *jobrunner.Config) {
		config.Browsers, config.Videos, config.Downloads = browsers, videos, downloads
	})
	require.NoError(t, err)
	require.Equal(t, "completed", result.Status, "%v", result.ErrorMessage)
	assert.Equal(t, []string{"ui"}, videos.nodes)
	assert.Equal(t, []string{"hello"}, downloads.contents)
	assert.Empty(t, server.other)
}

func TestAPlaceForFilesNeedsAnUnrecordedJob(t *testing.T) {
	config := jobrunner.Config{BaseURL: "http://x", JobToken: "t", RunnerID: "r", BootID: uuid.New()}
	_, err := jobrunner.NewClient(config)
	require.NoError(t, err)
	config.Videos = &keptVideos{}
	_, err = jobrunner.NewClient(config)
	require.Error(t, err)
	config.Videos, config.Downloads = nil, &keptDownloads{}
	_, err = jobrunner.NewClient(config)
	require.Error(t, err)
}
