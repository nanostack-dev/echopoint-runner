package node

import (
	"context"
	"errors"
	"io"
	"os"
	"time"

	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// BrowserDownloads is the place where the files that the pages of one run download go.
type BrowserDownloads interface {
	// SaveBrowserDownload keeps the file of a step, which counts from 0, in place of an earlier
	// one of that step. Its error does not fail the step, which waits for it. A content that
	// ends with an error is not the whole file.
	//
	// The page chose the name of the file, and it can hold a secret that the run learns later.
	// So it is only in the result of the run, where it is masked: the entry of `downloads` with
	// this step.
	SaveBrowserDownload(ctx context.Context, nodeID string, step int, content io.Reader) error
}

type browserDownloadsKey struct{}

// WithBrowserDownloads returns ctx giving the browser nodes run on it a place for the files
// that they download. Without one, or with nil, only their name, address and size are kept.
func WithBrowserDownloads(ctx context.Context, place BrowserDownloads) context.Context {
	return context.WithValue(ctx, browserDownloadsKey{}, place)
}

// What keep_downloads can say.
const (
	keepDownloadsWithoutSecrets = "without_secrets"
	keepDownloadsAll            = "all"
	keepDownloadsNone           = "none"
)

//nolint:gochecknoglobals // immutable lookup table
var keepDownloadsValues = []string{keepDownloadsWithoutSecrets, keepDownloadsAll, keepDownloadsNone}

const (
	// maxKeptDownloads is what Echopoint keeps for one node.
	maxKeptDownloads = 8
	// maxKeptDownloadBytes is for one file, whatever Echopoint accepts.
	maxKeptDownloadBytes = 50 << 20
	// keepDownloadsBudget is for all files of a node together: the run waits for them.
	keepDownloadsBudget = 2 * time.Minute
)

// Why the content of a download is not kept.
const (
	browserDownloadSecret      = "may_show_secret"
	browserDownloadTooLarge    = "too_large"
	browserDownloadTooMany     = "too_many"
	browserDownloadOverLimit   = "over_limit"
	browserDownloadOff         = "off"
	browserDownloadUnavailable = "unavailable"
	browserDownloadFailed      = "failed"
)

// BrowserDownload is a file that a page downloaded, in the result of its node, never its content.
// Without Kept and Omitted, nothing in the run was meant to keep it.
type BrowserDownload struct {
	steps.Download

	// Kept says that the BrowserDownloadStore has the content.
	Kept bool `json:"kept,omitempty"`
	// Omitted says why it has not.
	Omitted string `json:"omitted,omitempty"`
}

func browserDownloads(downloads []steps.Download) []BrowserDownload {
	var out []BrowserDownload
	for _, download := range downloads {
		out = append(out, BrowserDownload{Download: download})
	}
	return out
}

// BrowserDownloadFile is the whole content of a download.
type BrowserDownloadFile struct {
	Size    int64
	Content io.ReaderAt // readable until StoreBrowserDownload returns
}

// ErrBrowserDownloadOverLimit is for a BrowserDownloadStore that takes no file of this size.
var ErrBrowserDownloadOverLimit = errors.New("the file is larger than the limit of the organization")

// BrowserDownloadStore keeps the downloads of one run where others can read them. Unlike a
// BrowserDownloads, it gets a file only when the steps have ended, because the run can learn
// until then that the file holds a secret.
type BrowserDownloadStore interface {
	// StoreBrowserDownload keeps the file of a step, which counts from 0, in place of an earlier
	// one of that step.
	StoreBrowserDownload(ctx context.Context, nodeID string, step int, file BrowserDownloadFile) error
	// Open returns a context that ends when the store closes before the run ends, such as that of
	// a runner that stops.
	Open() context.Context
}

type browserDownloadStoreKey struct{}

// WithBrowserDownloadStore returns ctx giving the browser nodes run on it a store for the files
// that they download. A BrowserDownloads on the same ctx gets them instead.
func WithBrowserDownloadStore(ctx context.Context, store BrowserDownloadStore) context.Context {
	return context.WithValue(ctx, browserDownloadStoreKey{}, store)
}

// downloadShelf holds the downloads of one run of a node on the disk until its steps have ended.
// It is nil when the run has no store.
type downloadShelf struct {
	nodeID string
	store  BrowserDownloadStore
	keep   string
	files  map[int]shelvedDownload // by step
}

type shelvedDownload struct {
	file    *os.File // nil when omitted says why
	size    int64
	omitted string
}

func (n *BrowserNode) newDownloadShelf(ctx context.Context) *downloadShelf {
	store, _ := ctx.Value(browserDownloadStoreKey{}).(BrowserDownloadStore)
	if store == nil {
		return nil
	}
	return &downloadShelf{
		nodeID: n.GetID(), store: store, keep: n.Data.KeepDownloads, files: map[int]shelvedDownload{},
	}
}

// take writes the content of a download to a file. The steps read and count the rest of it.
func (s *downloadShelf) take(ctx context.Context, step int, content io.Reader) {
	taken := shelvedDownload{}
	switch {
	case s.keep == keepDownloadsNone:
		taken.omitted = browserDownloadOff
	case s.held() == maxKeptDownloads:
		taken.omitted = browserDownloadTooMany
	default:
		var err error
		if taken, err = shelve(content); err != nil {
			s.warn(ctx, step, browserDownloadFailed, err)
		}
	}
	s.files[step] = taken
}

func (s *downloadShelf) held() int {
	held := 0
	for _, taken := range s.files {
		if taken.file != nil {
			held++
		}
	}
	return held
}

func shelve(content io.Reader) (shelvedDownload, error) {
	failed := shelvedDownload{omitted: browserDownloadFailed}
	file, err := os.CreateTemp("", "echopoint-download-*")
	if err != nil {
		return failed, err
	}
	// Without a name, the file is gone with the runner, even when somebody kills it. Windows may
	// refuse that, and then remove does it.
	_ = os.Remove(file.Name())
	size, err := io.Copy(file, io.LimitReader(content, maxKeptDownloadBytes+1))
	switch {
	case err != nil:
		return failed, errors.Join(err, removeTemporary(file))
	case size > maxKeptDownloadBytes:
		return shelvedDownload{omitted: browserDownloadTooLarge}, removeTemporary(file)
	}
	return shelvedDownload{file: file, size: size}, nil
}

// send gives the files to the store, and writes in downloads what became of each.
func (s *downloadShelf) send(ctx context.Context, downloads []BrowserDownload) {
	if s == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, keepDownloadsBudget)
	defer cancel()
	defer context.AfterFunc(s.store.Open(), cancel)()
	down := false
	for i := range downloads {
		taken, step := s.files[downloads[i].Step], downloads[i].Step
		omitted, err := taken.omitted, error(nil)
		switch {
		case omitted != "":
		case taken.file == nil:
			omitted = browserDownloadFailed
		// After one that did not arrive, the others would only make the run wait.
		case down:
			omitted = browserDownloadUnavailable
		default:
			omitted, err = s.sendOne(ctx, step, taken)
			down = omitted == browserDownloadUnavailable
		}
		if err != nil {
			s.warn(ctx, step, omitted, err)
		}
		downloads[i].Kept, downloads[i].Omitted = omitted == "", omitted
	}
}

// sendOne returns why the file is not in the store, or nothing.
func (s *downloadShelf) sendOne(ctx context.Context, step int, taken shelvedDownload) (string, error) {
	if err := errors.Join(ctx.Err(), s.store.Open().Err()); err != nil {
		return browserDownloadUnavailable, err
	}
	// A sealed report has no list of downloads, so nobody could open the file.
	if redact.Sealed(ctx, s.nodeID) {
		return browserDownloadSecret, nil
	}
	if s.keep != keepDownloadsAll {
		secret, err := redact.MayHold(ctx, s.nodeID, io.NewSectionReader(taken.file, 0, taken.size))
		if err != nil {
			return browserDownloadFailed, err
		}
		if secret {
			return browserDownloadSecret, nil
		}
	}
	err := s.store.StoreBrowserDownload(ctx, s.nodeID, step, BrowserDownloadFile{Size: taken.size, Content: taken.file})
	switch {
	case errors.Is(err, ErrBrowserDownloadOverLimit):
		return browserDownloadOverLimit, err
	case err != nil:
		return browserDownloadUnavailable, err
	}
	return "", nil
}

func (s *downloadShelf) warn(ctx context.Context, step int, why string, cause error) {
	log.Warn().Str("nodeID", s.nodeID).Int("step", step).Str("reason", why).
		Str("error", redact.ErrorMessage(ctx, cause)).Msg("a download is not kept")
}

func (s *downloadShelf) remove() {
	if s == nil {
		return
	}
	for _, taken := range s.files {
		if taken.file == nil {
			continue
		}
		if err := removeTemporary(taken.file); err != nil {
			log.Warn().Err(err).Str("nodeID", s.nodeID).Msg("the temporary file of a download was not removed")
		}
	}
}

// removeTemporary closes a file whose name can be gone already.
func removeTemporary(file *os.File) error {
	err := file.Close()
	if removeErr := os.Remove(file.Name()); !errors.Is(removeErr, os.ErrNotExist) {
		err = errors.Join(err, removeErr)
	}
	return err
}

// downloadSaver is nil without a place and a shelf. The steps read and count the rest of the content
// themselves, so a place that fails changes nothing of what they do or report.
func (n *BrowserNode) downloadSaver(
	ctx context.Context, shelf *downloadShelf,
) func(steps.Download, io.Reader) error {
	place, _ := ctx.Value(browserDownloadsKey{}).(BrowserDownloads)
	if place == nil && shelf == nil {
		return nil
	}
	if place == nil {
		return func(download steps.Download, content io.Reader) error {
			shelf.take(ctx, download.Step, content)
			return nil
		}
	}
	return func(download steps.Download, content io.Reader) error {
		if err := place.SaveBrowserDownload(ctx, n.GetID(), download.Step, content); err != nil {
			log.Warn().Str("nodeID", n.GetID()).Int("step", download.Step).
				Str("error", redact.ErrorMessage(ctx, err)).Msg("a download was not saved")
		}
		return nil
	}
}
