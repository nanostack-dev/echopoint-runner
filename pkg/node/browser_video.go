package node

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/nanostack-dev/saltimbanque"
	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// maxBrowserVideoBytes is where a recording stops, whatever Echopoint accepts.
const maxBrowserVideoBytes = 50 << 20

// Why a result has no video.
const (
	browserVideoSecret      = "may_show_secret"
	browserVideoTooLarge    = "too_large"
	browserVideoOverLimit   = "over_limit"
	browserVideoNoConverter = "no_converter"
	browserVideoUnavailable = "unavailable"
	browserVideoFailed      = "failed"
)

const browserConverterMessage = "This format or quality needs ffmpeg on the machine of the runner, with the encoder " +
	"libaom-av1 or libsvtav1 for a quality below high. Install ffmpeg, or set SALTIMBANQUE_FFMPEG to its path. The " +
	"runner image for browser steps has it."

// BrowserVideo is the video of a browser node in its result, never its bytes. Omitted says why
// there is none, and the fields before it are empty then.
type BrowserVideo struct {
	ContentType string `json:"content_type,omitempty"`
	Width       int    `json:"width,omitempty"`
	Height      int    `json:"height,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	// Size is in bytes.
	Size    int64  `json:"size,omitempty"`
	Omitted string `json:"omitted,omitempty"`
	// Message says what the operator of the runner can do about Omitted. The runner writes it, so
	// it holds nothing of the page.
	Message string `json:"message,omitempty"`
}

// BrowserVideoFile is a finished video.
type BrowserVideoFile struct {
	ContentType string // video/mp4 or image/gif
	Size        int64
	Content     io.ReaderAt // readable until SaveBrowserVideo returns
}

// ErrBrowserVideoOverLimit is for a BrowserVideos that takes no video of this size.
var ErrBrowserVideoOverLimit = errors.New("the video is larger than the limit of the organization")

// BrowserVideos is the place where the videos of one run go.
type BrowserVideos interface {
	// SaveBrowserVideo keeps the video of a node, in place of an earlier one of that node. It
	// gives up by itself after some time: the node waits for it.
	SaveBrowserVideo(ctx context.Context, nodeID string, video BrowserVideoFile) error
}

// ClosingBrowserVideos is a BrowserVideos that can close before its run ends, such as that of a
// runner that stops. From then on nothing is recorded, and a conversion ends without a video.
type ClosingBrowserVideos interface {
	BrowserVideos
	// Open returns a context that ends when the place closes.
	Open() context.Context
}

type browserVideosKey struct{}

// WithBrowserVideos returns ctx giving the browser nodes run on it a place for their videos.
// Without one, or with nil, they record nothing and their results say so.
func WithBrowserVideos(ctx context.Context, place BrowserVideos) context.Context {
	return context.WithValue(ctx, browserVideosKey{}, place)
}

func browserVideosOf(ctx context.Context) BrowserVideos {
	place, _ := ctx.Value(browserVideosKey{}).(BrowserVideos)
	return place
}

// browserFilm is the video of one run of a node, from the setting to the place that keeps it. It
// is nil when the node asks for no video.
type browserFilm struct {
	nodeID      string
	place       BrowserVideos
	open        context.Context //nolint:containedctx // it is the life of the place, not of a call
	withSecrets bool
	maxBytes    int64
	file        *os.File // nil when nothing is recorded
	after       time.Duration
	video       *BrowserVideo
	// giveUp ends the conversion. It would end the steps too, so stepsEnded has to come first.
	giveUp context.CancelFunc
	// unwatch lets go of open, which lives as long as the runner.
	unwatch func() bool
}

// newFilm opens the file of the video. When it is clear before the first step that nobody would
// get the video, there is no file and nothing is recorded.
func (n *BrowserNode) newFilm(ctx context.Context, host *BrowserHost) *browserFilm {
	if n.Data.Video == nil {
		return nil
	}
	film := &browserFilm{
		nodeID:      n.GetID(),
		place:       browserVideosOf(ctx),
		open:        context.Background(),
		withSecrets: n.Data.Video.WithSecrets,
		maxBytes:    host.maxVideoBytes,
	}
	if place, ok := film.place.(ClosingBrowserVideos); ok {
		film.open = place.Open()
	}
	if film.place == nil || film.open.Err() != nil {
		film.omit(ctx, browserVideoUnavailable, nil)
		return film
	}
	// The page can show a secret output before a step reads it, and also when none does.
	if !film.withSecrets && (n.hasSecretOutput() || redact.HasSecrets(ctx)) {
		film.omit(ctx, browserVideoSecret, nil)
		return film
	}
	file, err := os.CreateTemp("", "echopoint-video-*")
	if err != nil {
		film.omit(ctx, browserVideoFailed, err)
		return film
	}
	film.file = file
	// Without a name, the file is gone with the runner, even when somebody kills it. Windows
	// may refuse that, and then remove does it.
	_ = os.Remove(file.Name())
	return film
}

// run does the steps, and records them when there is a file. Nothing about the video changes
// what the steps do or how they end.
func (f *browserFilm) run(
	ctx context.Context, page *saltimbanque.Page, script *steps.Script, options steps.Options,
) (*steps.Result, error) {
	if f == nil || f.file == nil {
		return steps.Run(ctx, page, script, options)
	}
	options.Video, options.VideoMayFail, options.MaxVideoBytes = f.file, true, f.maxBytes
	started := time.Now()
	recording, giveUp := context.WithCancel(ctx)
	defer giveUp()
	f.giveUp = giveUp
	report, err := steps.Run(recording, page, script, options)
	if f.unwatch != nil {
		f.unwatch()
	}
	f.after = max(time.Since(started)-time.Duration(report.DurationMS)*time.Millisecond, 0)
	if made := report.Video; made != nil {
		f.video = &BrowserVideo{
			ContentType: made.ContentType, Width: made.Width, Height: made.Height,
			DurationMs: made.DurationMS, Size: made.Bytes,
		}
		switch {
		case made.Err == nil:
		case errors.Is(made.Err, context.Canceled) && ctx.Err() == nil: // by stepsEnded
			f.omit(ctx, browserVideoUnavailable, made.Err)
		default:
			f.omit(ctx, whyNoVideo(made.Err), made.Err)
		}
	}
	return report, err
}

// mayAdd is how much longer than their timeout the steps can take with a video: the timeout
// stands still while the video shows an action, and the conversion comes after the last step.
func (f *browserFilm) mayAdd(count int) time.Duration {
	if f == nil || f.file == nil {
		return 0
	}
	const showing, conversion = 5 * time.Second, 2 * time.Minute // the limits of saltimbanque
	return conversion + time.Duration(count)*showing
}

// stepsEnded lets a place that closes end the conversion, which can take two minutes. The steps
// have their results by now.
func (f *browserFilm) stepsEnded() {
	if f != nil && f.giveUp != nil {
		f.unwatch = context.AfterFunc(f.open, f.giveUp)
	}
}

// waited is how long the end of the recording and its conversion took. It is no time of the steps.
func (f *browserFilm) waited() time.Duration {
	if f == nil {
		return 0
	}
	return f.after
}

// send gives the video to its place, and returns what the result says about it.
func (f *browserFilm) send(ctx context.Context) *BrowserVideo {
	switch {
	case f == nil:
		return nil
	case f.video == nil || f.video.Omitted != "":
		return f.video
	case ctx.Err() != nil:
		f.omit(ctx, browserVideoFailed, ctx.Err())
	case f.open.Err() != nil:
		f.omit(ctx, browserVideoUnavailable, context.Cause(f.open))
	// A parallel node can have learned one since the last picture.
	case !f.withSecrets && redact.HasSecrets(ctx):
		f.omit(ctx, browserVideoSecret, nil)
	default:
		err := f.place.SaveBrowserVideo(ctx, f.nodeID, BrowserVideoFile{
			ContentType: f.video.ContentType, Size: f.video.Size, Content: f.file,
		})
		switch {
		case errors.Is(err, ErrBrowserVideoOverLimit):
			f.omit(ctx, browserVideoOverLimit, err)
		case err != nil:
			f.omit(ctx, browserVideoUnavailable, err)
		}
	}
	return f.video
}

func whyNoVideo(err error) string {
	switch {
	case errors.Is(err, saltimbanque.ErrVideoSecret):
		return browserVideoSecret
	case errors.Is(err, saltimbanque.ErrVideoTooLarge):
		return browserVideoTooLarge
	case errors.Is(err, exec.ErrNotFound):
		return browserVideoNoConverter
	}
	return browserVideoFailed
}

// omit says why there is no video. The log of the runner has the cause.
func (f *browserFilm) omit(ctx context.Context, why string, cause error) {
	f.video = &BrowserVideo{Omitted: why}
	if why == browserVideoNoConverter {
		f.video.Message = browserConverterMessage
	}
	// Without a cause, this is how the run or the flow is set up.
	level := log.Warn()
	if cause == nil || errors.Is(cause, saltimbanque.ErrVideoSecret) || errors.Is(cause, context.Canceled) {
		level = log.Debug()
	}
	level.Str("nodeID", f.nodeID).Str("reason", why).Str("error", redact.ErrorMessage(ctx, cause)).
		Msg("browser node has no video")
}

func (f *browserFilm) remove() {
	if f == nil || f.file == nil {
		return
	}
	if err := removeTemporary(f.file); err != nil {
		log.Warn().Err(err).Str("nodeID", f.nodeID).Msg("the temporary file of a video was not removed")
	}
}
