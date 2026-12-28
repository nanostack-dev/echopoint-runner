//nolint:testpackage // white-box: drives the unexported job executor
package runtime

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// videoControlPlane accepts a job and records the calls in their order.
type videoControlPlane struct {
	// video answers an upload once the file is there. Nil answers 204.
	video func(w http.ResponseWriter, r *http.Request)

	mu    sync.Mutex
	calls []string // "video ui", "node.completed ui", "complete completed"
	size  int
	token string
	query string
	node  map[string]any // the result of the browser node
}

func (c *videoControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodPut:
		body, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		parts := strings.Split(r.URL.Path, "/")
		if parts[len(parts)-2] == "downloads" {
			c.calls = append(c.calls, "download "+parts[len(parts)-3]+" "+parts[len(parts)-1]+" "+string(body))
		} else {
			c.calls = append(c.calls, "video "+parts[len(parts)-2])
		}
		c.size, c.token, c.query = len(body), r.Header.Get("X-Job-Token"), r.URL.RawQuery
		c.mu.Unlock()
		if c.video != nil {
			c.video(w, r)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case strings.HasSuffix(r.URL.Path, "/events"):
		var body struct {
			Events []reportedEvent `json:"events"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, event := range body.Events {
			if strings.HasPrefix(event.Type, "node.") && event.Type != "node.started" {
				id, _ := event.Payload["nodeId"].(string)
				c.calls = append(c.calls, event.Type+" "+id)
				c.node, _ = event.Payload["result"].(map[string]any)
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"last_accepted_sequence": body.Events[len(body.Events)-1].Sequence,
		})
	case strings.HasSuffix(r.URL.Path, "/complete"):
		var body struct {
			Status string `json:"status"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.calls = append(c.calls, "complete "+body.Status)
		w.WriteHeader(http.StatusNoContent)
	default:
		_, _ = w.Write([]byte(`[]`))
	}
}

func testBrowsers(t *testing.T) *node.BrowserHost {
	t.Helper()
	host, err := node.NewBrowserHost(t.Context(), node.BrowserOptions{
		MaxConcurrent: 1, Network: node.BrowserNetworkPrivate,
	})
	if err != nil && os.Getenv("CI") == "" {
		t.Skipf("no browser: %v", err)
	}
	require.NoError(t, err)
	return host
}

func filmedJob(t *testing.T) *controlplane.ClaimedJob {
	t.Helper()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Shop</title><h1>Shop</h1>`))
	}))
	t.Cleanup(page.Close)
	return &controlplane.ClaimedJob{
		JobID: uuid.New(), ExecutionID: uuid.New(), FlowID: uuid.New(),
		FlowDefinition: json.RawMessage(`{"name":"shop","version":"1.0","edges":[],"nodes":[{"id":"ui","type":"browser",
			"display_name":"Shop","data":{"video":true,"steps":[{"goto":"` + page.URL + `"}]},"assertions":[],"outputs":[]}]}`),
	}
}

func TestVideoIsSentBeforeTheEventOfItsNode(t *testing.T) {
	browsers, controlPlane := testBrowsers(t), &videoControlPlane{}
	server := httptest.NewServer(controlPlane)
	defer server.Close()
	bootID := uuid.New()
	outcome, err := RunOne(t.Context(), testConfig(server.URL), "job-token", bootID, filmedJob(t), browsers)
	require.NoError(t, err)
	assert.Equal(t, "completed", outcome.Status)
	assert.Equal(t, []string{"video ui", "node.completed ui", "complete completed"}, controlPlane.calls)
	assert.Equal(t, "job-token", controlPlane.token)
	assert.Equal(t, "boot_id="+bootID.String()+"&runner_id=runner", controlPlane.query)
	video, ok := controlPlane.node["video"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "video/mp4", video["content_type"])
	assert.InDelta(t, controlPlane.size, video["size"], 0)
	assert.Positive(t, controlPlane.size)
}

func TestDownloadIsSentBeforeTheEventOfItsNode(t *testing.T) {
	browsers, controlPlane := testBrowsers(t), &videoControlPlane{}
	server := httptest.NewServer(controlPlane)
	defer server.Close()
	job := filmedJob(t)
	job.FlowDefinition = downloadingFlow(t)
	_, err := RunOne(t.Context(), testConfig(server.URL), "job-token", uuid.New(), job, browsers)
	require.NoError(t, err)
	assert.Equal(t, []string{"download ui 1 hello", "node.completed ui", "complete completed"}, controlPlane.calls)
	downloads, ok := controlPlane.node["downloads"].([]any)
	require.True(t, ok)
	require.Len(t, downloads, 1)
	download, ok := downloads[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "a.txt", download["file"])
	assert.Equal(t, true, download["kept"])
}

func downloadingFlow(t *testing.T) json.RawMessage {
	t.Helper()
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("<a download='a.txt' href='data:,hello'>Get</a>"))
	}))
	t.Cleanup(page.Close)
	return json.RawMessage(`{"name":"shop","version":"1.0","edges":[],"nodes":[{"id":"ui","type":"browser",
		"display_name":"Shop","data":{"steps":[{"goto":"` + page.URL + `"},{"click":{"text":"Get"},"downloads":"a"}]},
		"assertions":[],"outputs":[]}]}`)
}

// stopDuring runs a runner with one job until busy is closed, stops it, and returns how long the
// end took.
func stopDuring(
	t *testing.T,
	browsers *node.BrowserHost,
	controlPlane http.Handler,
	job *controlplane.ClaimedJob,
	busy <-chan struct{},
) time.Duration {
	t.Helper()
	var handedOut atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/next") {
			controlPlane.ServeHTTP(w, r)
			return
		}
		if handedOut.Swap(true) {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"job_id": job.JobID, "execution_id": job.ExecutionID, "flow_id": job.FlowID,
			"lease_expires_at": time.Now().Add(time.Minute), "flow_definition": job.FlowDefinition,
		})
	}))
	t.Cleanup(server.Close)
	config := testConfig(server.URL)
	config.ShutdownGracePeriod = 8 * time.Second
	r := newRuntime(config, controlplane.NewRunnerClient(controlplane.Config{
		BaseURL: server.URL, RequestTimeout: config.RequestTimeout, BrowserEnabled: true,
	}))
	r.browsers = browsers
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- r.Run(ctx) }()
	<-busy
	stop()
	started := time.Now()
	require.NoError(t, <-ended)
	return time.Since(started)
}

// A server that takes the file and never answers must not cost a stopping runner the report of
// its run.
func TestStoppingRunnerGivesUpAVideoToReportTheRun(t *testing.T) {
	browsers, held := testBrowsers(t), make(chan struct{})
	uploading := make(chan struct{})
	controlPlane := &videoControlPlane{video: func(http.ResponseWriter, *http.Request) {
		close(uploading)
		<-held
	}}
	defer close(held)
	took := stopDuring(t, browsers, controlPlane, filmedJob(t), uploading)
	assert.Less(t, took, 5*time.Second)
	controlPlane.mu.Lock()
	defer controlPlane.mu.Unlock()
	assert.Equal(t, []string{"video ui", "node.completed ui", "complete completed"}, controlPlane.calls)
	assert.Equal(t, map[string]any{"omitted": "unavailable"}, controlPlane.node["video"])
}

// Neither must a download.
func TestStoppingRunnerGivesUpADownloadToReportTheRun(t *testing.T) {
	browsers, held := testBrowsers(t), make(chan struct{})
	uploading := make(chan struct{})
	controlPlane := &videoControlPlane{video: func(http.ResponseWriter, *http.Request) {
		close(uploading)
		<-held
	}}
	defer close(held)
	job := filmedJob(t)
	job.FlowDefinition = downloadingFlow(t)
	took := stopDuring(t, browsers, controlPlane, job, uploading)
	assert.Less(t, took, 5*time.Second)
	controlPlane.mu.Lock()
	defer controlPlane.mu.Unlock()
	assert.Equal(t, []string{"download ui 1 hello", "node.completed ui", "complete completed"}, controlPlane.calls)
}

// Neither must a conversion, which takes up to two minutes. The grace period is shorter.
func TestStoppingRunnerCutsAConversionToReportTheRun(t *testing.T) {
	for _, settings := range []string{`{"format":"gif"}`, `{"quality":"low"}`} {
		t.Run(settings, func(t *testing.T) {
			browsers, controlPlane := testBrowsers(t), &videoControlPlane{}
			folder := t.TempDir()
			started := filepath.Join(folder, "started")
			// It lists its encoders, and then converts for a minute.
			script := "#!/bin/sh\ncase \"$*\" in *-encoders*) echo ' V libaom-av1 AV1'; exit;; esac\n" +
				": > '" + started + "'\nexec /bin/sleep 60\n"
			require.NoError(t, os.WriteFile(filepath.Join(folder, "ffmpeg"), []byte(script), 0o700))
			t.Setenv("SALTIMBANQUE_FFMPEG", filepath.Join(folder, "ffmpeg"))
			job := filmedJob(t)
			job.FlowDefinition = json.RawMessage(
				strings.Replace(string(job.FlowDefinition), `"video":true`, `"video":`+settings, 1))
			converting := make(chan struct{})
			go func() {
				defer close(converting)
				for t.Context().Err() == nil {
					if _, err := os.Stat(started); err == nil {
						return
					}
					time.Sleep(10 * time.Millisecond)
				}
			}()
			took := stopDuring(t, browsers, controlPlane, job, converting)
			assert.Less(t, took, 6*time.Second)
			controlPlane.mu.Lock()
			defer controlPlane.mu.Unlock()
			assert.Equal(t, []string{"node.completed ui", "complete completed"}, controlPlane.calls)
			assert.Equal(t, map[string]any{"omitted": "unavailable"}, controlPlane.node["video"])
		})
	}
}

// A lease that the control plane took back ends an upload too: the job is not ours any more.
func TestRejectedLeaseEndsAnUpload(t *testing.T) {
	browsers, held := testBrowsers(t), make(chan struct{})
	uploading := make(chan struct{})
	controlPlane := &videoControlPlane{video: func(http.ResponseWriter, *http.Request) {
		close(uploading)
		<-held
	}}
	server := httptest.NewServer(controlPlane)
	t.Cleanup(server.Close)
	t.Cleanup(func() { close(held) })
	r := newRuntime(testConfig(server.URL), controlplane.NewRunnerClient(controlplane.Config{BaseURL: server.URL}))
	r.browsers = browsers
	active := &activeJob{job: filmedJob(t)}
	r.storeActiveJob(active)
	ended := make(chan error, 1)
	go func() {
		_, err := r.executeClaimedJob(context.Background(), active)
		ended <- err
	}()
	<-uploading
	r.markJobRejected(active.job.JobID)
	select {
	case err := <-ended:
		require.ErrorIs(t, err, errLeaseRejected)
	case <-time.After(10 * time.Second):
		t.Fatal("the upload goes on after the lease is gone")
	}
	controlPlane.mu.Lock()
	defer controlPlane.mu.Unlock()
	assert.NotContains(t, controlPlane.calls, "complete completed")
}
