//nolint:testpackage // white-box: drives a Runtime built around a test client
package runtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// drainingControlPlane hands out one Job, then none, and records what the
// runner sends after stop.
type drainingControlPlane struct {
	mu         sync.Mutex
	claimed    chan struct{}
	handedOut  bool
	stoppedAt  time.Time
	heartbeats int
	claims     int
	completion controlplane.CompleteJobRequest
}

func (c *drainingControlPlane) stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stoppedAt = time.Now()
}

func (c *drainingControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stopped := !c.stoppedAt.IsZero()
	switch {
	case strings.HasSuffix(r.URL.Path, "/next"):
		if stopped {
			c.claims++
		}
		if c.handedOut {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		c.handedOut = true
		_ = json.NewEncoder(w).Encode(map[string]any{
			"job_id": uuid.New(), "execution_id": uuid.New(), "flow_id": uuid.New(),
			"lease_expires_at": time.Now().Add(30 * time.Second),
			"flow_definition": json.RawMessage(`{"name": "deploy", "version": "1.0", "edges": [],
				"nodes": [{"id": "roll-out", "display_name": "Roll out", "type": "delay", "data": {"duration": 500}}]}`),
		})
		close(c.claimed)
	case strings.HasSuffix(r.URL.Path, "/heartbeat"):
		if stopped {
			c.heartbeats++
		}
		_, _ = w.Write([]byte(`[]`))
	case strings.HasSuffix(r.URL.Path, "/complete"):
		_ = json.NewDecoder(r.Body).Decode(&c.completion)
		w.WriteHeader(http.StatusNoContent)
	default:
		_ = json.NewEncoder(w).Encode(controlplane.SendJobEventsResponse{LastAcceptedSequence: 1 << 20})
	}
}

// A runner told to stop finishes the runs it holds, within its grace period.
// The control plane takes a Job back when its 30 s lease is not renewed, so the
// heartbeats must go on until the last run has reported: without them a
// deployment that outlives the lease ends as lost whatever its outcome.
func TestStoppedRunnerRenewsItsLeasesUntilItsRunsEnd(t *testing.T) {
	controlPlane := &drainingControlPlane{claimed: make(chan struct{})}
	server := httptest.NewServer(controlPlane)
	t.Cleanup(server.Close)
	config := testConfig(server.URL)
	config.HeartbeatInterval = 20 * time.Millisecond
	config.ShutdownGracePeriod = 10 * time.Second
	r := newRuntime(config, controlplane.NewRunnerClient(controlplane.Config{
		BaseURL: server.URL, RequestTimeout: config.RequestTimeout,
	}))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- r.Run(ctx) }()

	<-controlPlane.claimed
	time.Sleep(50 * time.Millisecond) // the runner reads the claim answer
	controlPlane.stop()
	stop()

	select {
	case err := <-ended:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("the runner did not stop once its run had ended")
	}
	controlPlane.mu.Lock()
	defer controlPlane.mu.Unlock()
	assert.Equal(t, "completed", controlPlane.completion.Status, "the run in flight finishes and reports")
	assert.GreaterOrEqual(t, controlPlane.heartbeats, 5, "the lease renews while the run finishes")
	assert.LessOrEqual(t, controlPlane.claims, 1, "a stopping runner takes no new Job")
}

// The grace period is a bound: a run that outlives it does not hold the process.
func TestStoppedRunnerLeavesARunThatOutlivesItsGracePeriod(t *testing.T) {
	controlPlane := &drainingControlPlane{claimed: make(chan struct{})}
	server := httptest.NewServer(controlPlane)
	t.Cleanup(server.Close)
	config := testConfig(server.URL)
	config.ShutdownGracePeriod = 50 * time.Millisecond
	r := newRuntime(config, controlplane.NewRunnerClient(controlplane.Config{BaseURL: server.URL}))
	// The abandoned run ends while its server still answers, so it logs nothing
	// into a later test.
	t.Cleanup(r.workers.Wait)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- r.Run(ctx) }()
	<-controlPlane.claimed
	time.Sleep(50 * time.Millisecond)
	stoppedAt := time.Now()
	stop()

	select {
	case err := <-ended:
		require.NoError(t, err)
		assert.Less(t, time.Since(stoppedAt), 400*time.Millisecond)
	case <-time.After(5 * time.Second):
		t.Fatal("the runner outlived its grace period")
	}
}
