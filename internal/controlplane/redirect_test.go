package controlplane_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Every call carries the API key or the job token, and a completion the results
// of the run too. A 307 keeps method, headers and body.
func TestARedirectTakesNoCallToAnotherHost(t *testing.T) {
	jobID := uuid.New()
	content := []byte("a video")
	runnerClient := func(baseURL string) *controlplane.Client {
		return controlplane.NewRunnerClient(controlplane.Config{
			BaseURL: baseURL, RunnerAPIKey: "made-up-key", RequestTimeout: 5 * time.Second,
		})
	}
	jobClient := func(baseURL string) *controlplane.Client {
		return controlplane.NewJobClient(baseURL, "made-up-token", 5*time.Second)
	}
	for name, call := range map[string]func(ctx context.Context, baseURL string) error{
		"claim": func(ctx context.Context, baseURL string) error {
			_, err := runnerClient(baseURL).ClaimNext(ctx, controlplane.ClaimNextRequest{RunnerID: "runner-1"})
			return err
		},
		"complete": func(ctx context.Context, baseURL string) error {
			return jobClient(baseURL).Complete(ctx, jobID, controlplane.CompleteJobRequest{Status: "completed"})
		},
		"tests": func(ctx context.Context, baseURL string) error {
			_, err := runnerClient(baseURL).StartTests(
				spi.WithJobToken(ctx, "made-up-token"), baseURL+"/runner/jobs/job/tests/step")
			return err
		},
		"video": func(ctx context.Context, baseURL string) error {
			return jobClient(baseURL).SaveNodeVideo(ctx, jobID, "runner-1", uuid.New(), "page", node.BrowserVideoFile{
				ContentType: "video/mp4", Size: int64(len(content)), Content: bytes.NewReader(content),
			})
		},
	} {
		for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
			t.Run(name+" "+http.StatusText(status), func(t *testing.T) {
				reached := 0
				other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					reached++
					w.WriteHeader(http.StatusNoContent)
				}))
				t.Cleanup(other.Close)
				api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, other.URL+r.URL.Path, status)
				}))
				t.Cleanup(api.Close)

				err := call(context.Background(), api.URL)

				var answer *controlplane.StatusError
				require.ErrorAs(t, err, &answer)
				assert.Equal(t, status, answer.StatusCode)
				assert.Zero(t, reached, "the other host must not hear of the call")
			})
		}
	}
}

func TestARedirectWithinTheAPIIsFollowed(t *testing.T) {
	var body []byte
	var header http.Header
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/moved" {
			http.Redirect(w, r, "/moved", http.StatusTemporaryRedirect)
			return
		}
		body, _ = io.ReadAll(r.Body)
		header = r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(api.Close)
	client := controlplane.NewJobClient(api.URL, "made-up-token", 5*time.Second)

	err := client.Complete(context.Background(), uuid.New(), controlplane.CompleteJobRequest{Status: "completed"})

	require.NoError(t, err)
	assert.Contains(t, string(body), `"status":"completed"`)
	assert.Equal(t, "made-up-token", header.Get("X-Job-Token"))
	assert.NotContains(t, header, "Referer")
}
