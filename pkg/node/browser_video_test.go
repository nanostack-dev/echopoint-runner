package node_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/draw"
	"image/gif"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// videoShelf is a place for videos that keeps them in memory. save can answer in its place.
type videoShelf struct {
	mu    sync.Mutex
	saved map[string][]byte
	types []string
	save  func() error
}

func (s *videoShelf) SaveBrowserVideo(_ context.Context, nodeID string, video node.BrowserVideoFile) error {
	if s.save != nil {
		if err := s.save(); err != nil {
			return err
		}
	}
	content, err := io.ReadAll(io.NewSectionReader(video.Content, 0, video.Size+1))
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.saved == nil {
		s.saved = map[string][]byte{}
	}
	s.saved[nodeID] = content
	s.types = append(s.types, video.ContentType)
	return nil
}

// movingPage counts to 20 in one second. It calls seen when it opens.
func movingPage(t *testing.T, seen func()) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/seen" {
			seen()
			return
		}
		_, _ = w.Write([]byte(`<title>Shop</title><style>body{font:bold 60px sans-serif}</style><p id="n">0</p>
			<p data-testid="code">AB</p><script>setInterval(() => n.textContent < 20 && n.textContent++, 50); fetch("/seen")</script>`))
	}))
	t.Cleanup(server.Close)
	return server
}

// videoData is a step that watches the page for a moment and then does more.
func videoData(server *httptest.Server, video, more string) string {
	return `{"base_url":"` + server.URL + `","viewport":"640x360","video":` + video + `,"steps":[{"goto":"/"},
		{"expect":{"css":"#n"},"text":"20"}` + more + `]}`
}

// noVideoStays fails when the file of a video is left behind. Call it before the node runs.
func noVideoStays(t *testing.T) {
	t.Helper()
	folder := t.TempDir()
	t.Setenv("TMPDIR", folder)
	t.Cleanup(func() {
		left, err := filepath.Glob(filepath.Join(folder, "echopoint-video-*"))
		assert.NoError(t, err)
		assert.Empty(t, left, "the file of the video stays behind")
	})
}

func TestBrowserVideo_Settings(t *testing.T) {
	const goTo = `,"steps":[{"goto":"https://example.com"}]}`
	for _, tt := range []struct {
		name, video string
		want        *steps.Video
		wantErr     string
	}{
		{"true", `true`, &steps.Video{}, ""},
		{"no settings", `{}`, &steps.Video{}, ""},
		{"false", `false`, nil, ""},
		{"null", `null`, nil, ""},
		{"all settings", `{"format":"gif","size":"960x540","quality":"low","fps":5,"show_actions":true,"with_secrets":true}`,
			&steps.Video{Format: "gif", Size: &steps.Viewport{Width: 960, Height: 540}, Quality: "low", FPS: 5,
				ShowActions: true, WithSecrets: true}, ""},
		{"another format", `{"format":"webm"}`, nil, "use one of mp4, gif"},
		{"a key that is not there", `{"colour":"red"}`, nil, "colour"},
		{"a quality that is not there", `{"quality":"best"}`, nil, `unknown quality "best"`},
		{"too many pictures", `{"fps":61}`, nil, "60"},
		{"text", `"yes"`, nil, "write true, or the settings"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, err := decodeBrowser(t, `{"video":`+tt.video+goTo)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			browser, ok := n.(*node.BrowserNode)
			require.True(t, ok)
			assert.Equal(t, tt.want, browser.Data.Video)
			assert.Equal(t, tt.want, browser.Data.Script().Video)
			// What is stored reads back as the same settings.
			encoded, err := json.Marshal(browser.Data)
			require.NoError(t, err)
			var again node.BrowserData
			require.NoError(t, json.Unmarshal(encoded, &again))
			assert.Equal(t, tt.want, again.Video)
		})
	}
}

func TestBrowserVideo_IsSavedAndDescribed(t *testing.T) {
	host, server, shelf := browserHost(t), movingPage(t, func() {}), &videoShelf{}
	noVideoStays(t)
	result, err := runBrowserNode(
		node.WithBrowserVideos(t.Context(), shelf),
		t,
		host,
		videoData(server, `true`, ""),
		nil,
	)
	require.NoError(t, err)

	content := shelf.saved["ui"]
	require.Greater(t, len(content), 1000)
	assert.Equal(t, "ftyp", string(content[4:8]), "the content is an mp4 file")
	require.NotNil(t, result.Video)
	assert.Equal(t, node.BrowserVideo{
		ContentType: "video/mp4",
		Width:       640,
		Height:      360,
		DurationMs:  result.Video.DurationMs,
		Size:        int64(len(content)),
	}, *result.Video)
	assert.Greater(t, result.Video.DurationMs, int64(700))
	assert.Less(t, result.Video.DurationMs, result.DurationMs+2000)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	assert.Less(t, len(encoded), 4000, "the video is not in the result")
}

func TestBrowserVideo_NoVideoWithoutTheSetting(t *testing.T) {
	host, server, shelf := browserHost(t), movingPage(t, func() {}), &videoShelf{}
	result, err := runBrowserNode(
		node.WithBrowserVideos(t.Context(), shelf),
		t,
		host,
		videoData(server, `false`, ""),
		nil,
	)
	require.NoError(t, err)
	assert.Nil(t, result.Video)
	assert.Empty(t, shelf.saved)
}

// People need the video of a failure most.
func TestBrowserVideo_OfAFailure(t *testing.T) {
	host, server, shelf := browserHost(t), movingPage(t, func() {}), &videoShelf{}
	noVideoStays(t)
	result, err := runBrowserNode(node.WithBrowserVideos(t.Context(), shelf), t, host,
		videoData(server, `{"size":"320x320"}`, `,{"click":{"role":"button","name":"Pay"},"timeout_ms":300}`), nil)
	assert.Equal(t, "BROWSER_STEP_FAILED", spi.ErrorCode(err))
	require.NotNil(t, result.Video)
	assert.Equal(t, int64(len(shelf.saved["ui"])), result.Video.Size)
	assert.Positive(t, result.Video.Size)
	assert.Equal(t, []int{320, 180}, []int{result.Video.Width, result.Video.Height})
}

// A gif, and an mp4 of a quality below high, are made by ffmpeg from the recording.
func TestBrowserVideo_Converted(t *testing.T) {
	host, server := browserHost(t), movingPage(t, func() {})
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("a conversion needs ffmpeg")
	}
	converted := func(t *testing.T, video string) (node.BrowserVideo, []byte) {
		t.Helper()
		noVideoStays(t)
		shelf := &videoShelf{}
		result, err := runBrowserNode(
			node.WithBrowserVideos(t.Context(), shelf),
			t,
			host,
			videoData(server, video, ""),
			nil,
		)
		require.NoError(t, err)
		require.NotNil(t, result.Video)
		require.Empty(t, result.Video.Omitted)
		assert.Empty(t, result.Steps[len(result.Steps)-1].Warnings, "the conversion worked")
		assert.Equal(t, []string{result.Video.ContentType}, shelf.types)
		return *result.Video, shelf.saved["ui"]
	}
	t.Run("gif", func(t *testing.T) {
		video, content := converted(t, `{"format":"gif"}`)
		assert.Equal(t, "image/gif", video.ContentType)
		picture, err := gif.DecodeAll(bytes.NewReader(content))
		require.NoError(t, err)
		assert.Equal(t, []int{video.Width, video.Height}, []int{picture.Config.Width, picture.Config.Height})
		assert.Greater(t, len(picture.Image), 5, "the page changed twenty times in a second")
		long := 0
		for _, hundredths := range picture.Delay {
			long += hundredths
		}
		assert.InDelta(t, video.DurationMs, long*10, 300)
		// The page is white with black digits.
		dark, first := 0, picture.Image[0]
		canvas := image.NewRGBA(image.Rect(0, 0, video.Width, video.Height))
		draw.Draw(canvas, canvas.Rect, first, image.Point{}, draw.Src)
		for _, next := range picture.Image[1:] {
			draw.Draw(canvas, next.Rect, next, next.Rect.Min, draw.Over)
		}
		for i := 0; i < len(canvas.Pix); i += 4 {
			if canvas.Pix[i] < 64 && canvas.Pix[i+1] < 64 && canvas.Pix[i+2] < 64 {
				dark++
			}
		}
		assert.Greater(t, dark, 500)
		assert.Less(t, dark, len(canvas.Pix)/4/4)
	})
	t.Run("low quality", func(t *testing.T) {
		video, content := converted(t, `{"quality":"low"}`)
		assert.Equal(t, "video/mp4", video.ContentType)
		assert.Equal(t, "ftyp", string(content[4:8]))
	})
}

// Whatever happens to the video, the step passes and says why there is none.
func TestBrowserVideo_NeverFailsTheStep(t *testing.T) {
	host, server := browserHost(t), movingPage(t, func() {})
	for _, tt := range []struct {
		name, video, omitted string
		place                node.BrowserVideos
		before               func(t *testing.T)
		limit                int64
	}{
		{name: "no place", video: `true`, omitted: "unavailable"},
		{name: "a place that is down", video: `true`, omitted: "unavailable",
			place: &videoShelf{save: func() error { return errors.New("connection refused") }}},
		{name: "a place with a smaller limit", video: `true`, omitted: "over_limit",
			place: &videoShelf{save: func() error { return errors.Join(node.ErrBrowserVideoOverLimit) }}},
		{name: "no ffmpeg", video: `{"format":"gif"}`, omitted: "no_converter", place: &videoShelf{},
			before: func(t *testing.T) { t.Setenv("SALTIMBANQUE_FFMPEG", "/no/such/ffmpeg") }},
		{name: "more than the largest file", video: `true`, omitted: "too_large", place: &videoShelf{}, limit: 500},
	} {
		t.Run(tt.name, func(t *testing.T) {
			noVideoStays(t)
			if tt.before != nil {
				tt.before(t)
			}
			ctx, limited := t.Context(), host
			if tt.place != nil {
				ctx = node.WithBrowserVideos(ctx, tt.place)
			}
			if tt.limit > 0 {
				limited = node.BrowserHostWithMaxVideoForTest(host, tt.limit)
			}
			result, err := runBrowserNode(ctx, t, limited, videoData(server, tt.video, ""), nil)
			require.NoError(t, err)
			require.NotNil(t, result.Video)
			message := ""
			if tt.omitted == "no_converter" {
				message = result.Video.Message
				assert.Contains(t, message, "Install ffmpeg")
			}
			assert.Equal(t, node.BrowserVideo{Omitted: tt.omitted, Message: message}, *result.Video)
			if shelf, ok := tt.place.(*videoShelf); ok {
				assert.Empty(t, shelf.saved)
			}
		})
	}
}

// Nothing can cover a secret in a video, so one that the run knows, or can still learn in this
// node, leaves none. The author can say that it may be seen.
func TestBrowserVideo_OfARunWithSecrets(t *testing.T) {
	host := browserHost(t)
	for _, tt := range []struct {
		name, more, outputs string
		redactor            *redact.Redactor
		// meanwhile happens in a parallel node while the page is open.
		meanwhile func(ctx context.Context)
	}{
		{name: "a secret input", redactor: redact.New(map[string]any{"KEY": "key-of-the-run"}, []string{"KEY"})},
		{name: "a value read as a secret", more: `,{"read":{"testid":"code"},"save_as":"code","secret":true}`},
		{name: "a declared secret output",
			outputs: `[{"name":"code","secret":true,"extractor":{"type":"json_path","path":"$.title"}}]`},
		{name: "a secret that a parallel node learns",
			meanwhile: func(ctx context.Context) { redact.LearnOutput(ctx, "mint", "token", "tok-98765-abc") }},
		{name: "a short secret that a parallel node learns, which is masked by name only",
			meanwhile: func(ctx context.Context) { redact.LearnOutput(ctx, "mint", "pin", "4821") }},
	} {
		for _, allowed := range []bool{false, true} {
			name := tt.name
			if allowed {
				name += ", allowed"
			}
			t.Run(name, func(t *testing.T) {
				redactor := tt.redactor
				if redactor == nil {
					redactor = &redact.Redactor{}
				}
				ctx := redact.WithLearner(t.Context(), redactor)
				server := movingPage(t, func() {
					if tt.meanwhile != nil {
						tt.meanwhile(ctx)
					}
				})
				noVideoStays(t)
				shelf := &videoShelf{}
				video := `true`
				if allowed {
					video = `{"with_secrets":true}`
				}
				outputs := tt.outputs
				if outputs == "" {
					outputs = `[]`
				}
				n, err := node.UnmarshalNode([]byte(`{"id":"ui","type":"browser","outputs":` + outputs +
					`,"data":` + videoData(server, video, tt.more) + `}`))
				require.NoError(t, err)
				ctx = node.WithBrowserVideos(node.WithBrowsers(ctx, host), shelf)
				result, err := n.Execute(spi.ExecutionContext{Ctx: ctx, Inputs: map[string]any{}})
				require.NoError(t, err)
				browser, ok := result.(*node.BrowserExecutionResult)
				require.True(t, ok)
				require.NotNil(t, browser.Video)
				if allowed {
					assert.Empty(t, browser.Video.Omitted)
					assert.Len(t, shelf.saved["ui"], int(browser.Video.Size))
					return
				}
				assert.Equal(t, node.BrowserVideo{Omitted: "may_show_secret"}, *browser.Video)
				assert.Empty(t, shelf.saved)
			})
		}
	}
}

// A slow server must neither make the step look slow, for an assertion on duration_ms, nor hold
// the place of the next browser.
func TestBrowserVideo_IsSentWhenTheBrowserIsGone(t *testing.T) {
	browserHost(t)
	host, err := node.NewBrowserHost(
		t.Context(),
		node.BrowserOptions{MaxConcurrent: 1, Network: node.BrowserNetworkPrivate},
	)
	require.NoError(t, err)
	server := movingPage(t, func() {})
	const slow = 3 * time.Second
	shelf := &videoShelf{save: func() error {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		_, nextErr := runBrowserNode(ctx, t, host, `{"steps":[{"goto":"`+server.URL+`"}]}`, nil)
		time.Sleep(slow)
		return nextErr
	}}
	started := time.Now()
	result, err := runBrowserNode(
		node.WithBrowserVideos(t.Context(), shelf),
		t,
		host,
		videoData(server, `true`, ""),
		nil,
	)
	require.NoError(t, err)
	assert.Empty(t, result.Video.Omitted, "the next node got the browser")
	assert.Less(t, result.DurationMs, (time.Since(started) - slow).Milliseconds())
	assert.Equal(t, result.DurationMs, result.Outputs["duration_ms"])
}

// Nobody waits for the video of a run that was cancelled.
func TestBrowserVideo_OfACancelledRun(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	host, server, shelf := browserHost(t), movingPage(t, func() { time.AfterFunc(time.Second, cancel) }), &videoShelf{}
	noVideoStays(t)
	result, err := runBrowserNode(node.WithBrowserVideos(ctx, shelf), t, host,
		videoData(server, `true`, `,{"expect":"page","title":"Never","timeout_ms":60000}`), nil)
	assert.Equal(t, "BROWSER_CANCELLED", spi.ErrorCode(err))
	require.NotNil(t, result.Video)
	assert.Equal(t, node.BrowserVideo{Omitted: "failed"}, *result.Video)
	assert.Empty(t, shelf.saved)
}

// slowConverter stands in for an ffmpeg that works for this long and then fails.
func slowConverter(t *testing.T, seconds string) {
	t.Helper()
	program := filepath.Join(t.TempDir(), "ffmpeg")
	require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\n/bin/sleep "+seconds+"\nexit 1\n"), 0o700))
	t.Setenv("SALTIMBANQUE_FFMPEG", program)
}

// The page lives on while its video is converted. A title or an address that it takes on then is
// not what the steps ended with, and an assertion on it would pass or fail by the setting of the video.
func TestBrowserVideo_OutputsAreThoseOfTheEndOfTheSteps(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Saved</title><button>Save</button><script>
			document.querySelector("button").onclick = () => setTimeout(() => {
				document.title = "Signed out"; history.pushState({}, "", "/signed-out") }, 1000)</script>`))
	}))
	t.Cleanup(server.Close)
	host := browserHost(t)
	slowConverter(t, "2")
	for name, tt := range map[string]struct{ last, code string }{
		"passed": {`{"click":{"role":"button","name":"Save"}}`, ""},
		"failed": {`{"click":{"role":"button","name":"Save"}},{"expect":"page","title":"Never","timeout_ms":100}`,
			"BROWSER_EXPECTATION_FAILED"},
	} {
		t.Run(name, func(t *testing.T) {
			started := time.Now()
			result, err := runBrowserNode(node.WithBrowserVideos(t.Context(), &videoShelf{}), t, host,
				`{"base_url":"`+server.URL+`","video":{"format":"gif"},"steps":[{"goto":"/"},`+tt.last+`]}`, nil)
			assert.Equal(t, tt.code, spi.ErrorCode(err))
			assert.Equal(t, node.BrowserVideo{Omitted: "failed"}, *result.Video, "the conversion ran")
			assert.Equal(t, "Saved", result.Title)
			assert.Equal(t, server.URL+"/", result.FinalURL)
			assert.Equal(t, "Saved", result.Outputs["title"])
			assert.Less(t, result.DurationMs, (time.Since(started) - 2*time.Second).Milliseconds(),
				"the two seconds of the conversion are no time of the step")
		})
	}
}

// Showing the actions must not take the time limit away from a step whose element never comes.
func TestBrowserVideo_ShowActionsKeepsTheLimitOfAStep(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	started := time.Now()
	result, err := runBrowserNode(node.WithBrowserVideos(ctx, &videoShelf{}), t, browserHost(t),
		videoData(movingPage(t, func() {}), `{"show_actions":true}`,
			`,{"fill":{"label":"Email"},"value":"a@example.com","timeout_ms":500}`), nil)
	assert.Equal(t, "BROWSER_STEP_FAILED", spi.ErrorCode(err))
	assert.Less(t, time.Since(started), 12*time.Second)
	assert.Empty(t, result.Video.Omitted)
}

// A step that did not start has no video to miss.
func TestBrowserVideo_OfAStepThatDidNotStart(t *testing.T) {
	result, err := runBrowserNode(node.WithBrowserVideos(t.Context(), &videoShelf{}), t, &node.BrowserHost{},
		`{"video":true,"steps":[{"goto":"https://example.com/{{id}}"}]}`, nil)
	require.Error(t, err)
	assert.Nil(t, result.Video)
}
