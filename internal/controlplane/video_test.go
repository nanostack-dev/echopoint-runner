package controlplane_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

type receivedVideo struct {
	method, path, query string
	header              http.Header
	length              int64
	protocol            string
	complete            bool
}

// videoServer takes videos and answers the attempt with the number i (from 0) with answers[i],
// the last one from then on.
type videoServer struct {
	want    []byte
	answers []func(w http.ResponseWriter, r *http.Request)

	mu       sync.Mutex
	received []receivedVideo
}

func (s *videoServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	answer := s.answers[min(len(s.received), len(s.answers)-1)]
	s.received = append(s.received, receivedVideo{
		method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery, header: r.Header.Clone(),
		length: r.ContentLength, protocol: r.Proto,
	})
	s.mu.Unlock()
	answer(w, r)
}

// take reads the whole body and answers with status and body.
func (s *videoServer) take(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		got, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.received[len(s.received)-1].complete = bytes.Equal(got, s.want)
		s.mu.Unlock()
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

// refuse answers before it reads the body.
func refuse(status int, body string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}
}

const noStore = `{"errors":[{"code":"FILE_STORE_UNAVAILABLE","message":"no store"}]}`

func saveVideo(
	t *testing.T,
	state *videoServer,
	http2 bool,
	client func(url string) *controlplane.Client,
) (uuid.UUID, error) {
	t.Helper()
	server := httptest.NewUnstartedServer(state)
	if http2 {
		server.EnableHTTP2 = true
		server.StartTLS()
	} else {
		server.Start()
	}
	t.Cleanup(server.Close)
	c := client(server.URL)
	config := server.TLS.Clone()
	if http2 {
		config = server.Client().Transport.(*http.Transport).TLSClientConfig //nolint:forcetypeassert // httptest
	}
	controlplane.SetVideoLimits(c, 20*time.Second, time.Second, config)
	jobID := uuid.New()
	ctx := spi.WithTraceContext(t.Context(), spi.TraceContext{
		Traceparent: "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	})
	return jobID, c.SaveNodeVideo(
		ctx,
		jobID,
		"runner-1",
		uuid.MustParse("11111111-1111-4111-8111-111111111111"),
		"check out/1",
		node.BrowserVideoFile{
			ContentType: "video/mp4",
			Size:        int64(len(state.want)),
			Content:     bytes.NewReader(state.want),
		},
	)
}

func byAPIKey(url string) *controlplane.Client {
	return controlplane.NewRunnerClient(
		controlplane.Config{BaseURL: url, OrganizationID: "org-1", RunnerAPIKey: "key-1"},
	)
}

func byJobToken(url string) *controlplane.Client {
	return controlplane.NewJobClient(url, "token-1", time.Minute)
}

func TestSaveNodeVideo_Request(t *testing.T) {
	for _, tt := range []struct {
		name            string
		client          func(string) *controlplane.Client
		headers, absent map[string]string
	}{
		{"a self-hosted runner", byAPIKey, map[string]string{"X-Api-Key": "key-1", "X-Organization-Id": "org-1"},
			map[string]string{"X-Job-Token": ""}},
		{"a cloud or ephemeral job", byJobToken, map[string]string{"X-Job-Token": "token-1"},
			map[string]string{"X-Api-Key": "", "X-Organization-Id": ""}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			state := &videoServer{want: bytes.Repeat([]byte("video"), 100<<10)}
			state.answers = append(state.answers, state.take(http.StatusNoContent, ""))
			jobID, err := saveVideo(t, state, false, tt.client)
			require.NoError(t, err)
			require.Len(t, state.received, 1)
			got := state.received[0]
			assert.Equal(t, http.MethodPut, got.method)
			assert.Equal(t, "/runner/jobs/"+jobID.String()+"/nodes/check%20out%2F1/video", got.path)
			assert.Equal(t, "boot_id=11111111-1111-4111-8111-111111111111&runner_id=runner-1", got.query)
			assert.Equal(t, "video/mp4", got.header.Get("Content-Type"))
			assert.NotEmpty(t, got.header.Get("Traceparent"))
			assert.Equal(t, int64(len(state.want)), got.length)
			assert.True(t, got.complete)
			for name, value := range tt.headers {
				assert.Equal(t, value, got.header.Get(name))
			}
			for name := range tt.absent {
				assert.NotContains(t, got.header, name)
			}
		})
	}
}

func TestSaveNodeVideo_Answers(t *testing.T) {
	large := bytes.Repeat([]byte("video"), 4<<20)
	for _, tt := range []struct {
		name      string
		answers   func(s *videoServer) []func(http.ResponseWriter, *http.Request)
		attempts  int
		status    int // 0 for a success
		overLimit bool
	}{
		{"a redeploy", func(s *videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){
				s.take(http.StatusBadGateway, "bad gateway"), s.take(http.StatusServiceUnavailable, "no backend"),
				s.take(http.StatusNoContent, ""),
			}
		}, 3, 0, false},
		{"an Echopoint without this path", func(*videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){refuse(http.StatusNotFound, "404 page not found")}
		}, 4, http.StatusNotFound, false},
		{"a job that is not ours", func(*videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){
				refuse(http.StatusNotFound, `{"errors":[{"code":"RUNNER_JOB_NOT_FOUND","message":"gone"}]}`)}
		}, 1, http.StatusNotFound, false},
		{"a job that is over", func(*videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){refuse(http.StatusConflict, "")}
		}, 1, http.StatusConflict, false},
		{"over the limit of the license", func(*videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){refuse(http.StatusRequestEntityTooLarge, "")}
		}, 1, http.StatusRequestEntityTooLarge, true},
		{"no store", func(*videoServer) []func(http.ResponseWriter, *http.Request) {
			return []func(http.ResponseWriter, *http.Request){refuse(http.StatusServiceUnavailable, noStore)}
		}, 1, http.StatusServiceUnavailable, false},
	} {
		for _, http2 := range []bool{false, true} {
			name := tt.name + ", HTTP/1.1"
			if http2 {
				name = tt.name + ", HTTP/2"
			}
			t.Run(name, func(t *testing.T) {
				state := &videoServer{want: large}
				state.answers = tt.answers(state)
				_, err := saveVideo(t, state, http2, byAPIKey)
				state.mu.Lock()
				defer state.mu.Unlock()
				assert.Len(t, state.received, tt.attempts)
				if tt.status == 0 {
					require.NoError(t, err)
					assert.True(
						t,
						state.received[len(state.received)-1].complete,
						"the last attempt sends the whole file again",
					)
					return
				}
				var answer *controlplane.StatusError
				require.ErrorAs(t, err, &answer)
				assert.Equal(t, tt.status, answer.StatusCode)
				if tt.overLimit {
					require.ErrorIs(t, err, node.ErrBrowserVideoOverLimit)
				}
			})
		}
	}
}

// A server that takes the file and says nothing, or that does not even take it, holds the run for
// a bounded time, and once.
func TestSaveNodeVideo_ASilentServer(t *testing.T) {
	for _, http2 := range []bool{false, true} {
		for name, readsBody := range map[string]bool{"after the file": true, "before the file": false} {
			protocol := "HTTP/1.1"
			if http2 {
				protocol = "HTTP/2.0"
			}
			t.Run(name+", "+protocol, func(t *testing.T) {
				state := &videoServer{want: bytes.Repeat([]byte("video"), 4<<20)}
				released := make(chan struct{})
				state.answers = append(state.answers, func(_ http.ResponseWriter, r *http.Request) {
					if readsBody {
						_, _ = io.Copy(io.Discard, r.Body)
					}
					<-released
				})
				server := httptest.NewUnstartedServer(state)
				server.EnableHTTP2 = http2
				server.StartTLS()
				t.Cleanup(server.Close)
				t.Cleanup(func() { close(released) })
				client := byAPIKey(server.URL)
				controlplane.SetVideoLimits(client, 3*time.Second, time.Second,
					server.Client().Transport.(*http.Transport).TLSClientConfig) //nolint:forcetypeassert // httptest
				started := time.Now()
				err := client.SaveNodeVideo(
					context.Background(),
					uuid.New(),
					"runner-1",
					uuid.New(),
					"ui",
					node.BrowserVideoFile{
						ContentType: "video/mp4", Size: int64(len(state.want)), Content: bytes.NewReader(state.want),
					},
				)
				require.Error(t, err)
				assert.Less(t, time.Since(started), 5*time.Second)
				state.mu.Lock()
				defer state.mu.Unlock()
				require.Len(t, state.received, 1)
				assert.Equal(t, protocol, state.received[0].protocol)
			})
		}
	}
}

func TestSaveNodeDownload(t *testing.T) {
	for name, content := range map[string][]byte{"a file": []byte("id\n1\n"), "an empty file": {}} {
		t.Run(name, func(t *testing.T) {
			state := &videoServer{want: content}
			state.answers = append(state.answers, state.take(http.StatusBadGateway, "bad gateway"),
				state.take(http.StatusNoContent, ""))
			server := httptest.NewServer(state)
			t.Cleanup(server.Close)
			client := byJobToken(server.URL)
			controlplane.SetVideoLimits(client, 20*time.Second, time.Second, nil)
			jobID := uuid.New()
			require.NoError(t, client.SaveNodeDownload(t.Context(), jobID, "runner-1", uuid.New(), "check out/1", 12,
				node.BrowserDownloadFile{Size: int64(len(content)), Content: bytes.NewReader(content)}))
			require.Len(t, state.received, 2)
			got := state.received[1]
			assert.Equal(t, http.MethodPut, got.method)
			assert.Equal(t, "/runner/jobs/"+jobID.String()+"/nodes/check%20out%2F1/downloads/12", got.path)
			assert.Equal(t, "application/octet-stream", got.header.Get("Content-Type"))
			assert.Equal(t, int64(len(content)), got.length)
			assert.True(t, got.complete)
		})
	}
}

func TestSaveNodeDownload_OverTheLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(refuse(http.StatusRequestEntityTooLarge, "")))
	t.Cleanup(server.Close)
	err := byAPIKey(server.URL).SaveNodeDownload(t.Context(), uuid.New(), "runner-1", uuid.New(), "ui", 1,
		node.BrowserDownloadFile{Size: 1, Content: bytes.NewReader([]byte("x"))})
	require.ErrorIs(t, err, node.ErrBrowserDownloadOverLimit)
	require.NotErrorIs(t, err, node.ErrBrowserVideoOverLimit)
}
