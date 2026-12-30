package node

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nanostack-dev/saltimbanque"
	"github.com/nanostack-dev/saltimbanque/steps"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Error codes of the browser node. A script that started is never retried: its
// clicks may have changed something.
const (
	// BrowserNotEnabledCode fails a browser node on a runner whose operator did
	// not enable it (runner.WithBrowsers, ECHOPOINT_BROWSER_ENABLED).
	BrowserNotEnabledCode        = "BROWSER_NOT_ENABLED"
	browserNeedsSelfHostedCode   = "BROWSER_NEEDS_SELF_HOSTED_RUNNER"
	browserInputInvalidCode      = "BROWSER_INPUT_INVALID"
	browserStartFailedCode       = "BROWSER_START_FAILED"
	browserStepFailedCode        = "BROWSER_STEP_FAILED"
	browserExpectationFailedCode = "BROWSER_EXPECTATION_FAILED"
	browserPageErrorCode         = "BROWSER_PAGE_ERROR"
	browserTimeoutCode           = "BROWSER_TIMEOUT"
	browserCrashedCode           = "BROWSER_CRASHED"
	browserAddressRefusedCode    = "BROWSER_ADDRESS_REFUSED"
	browserNetworkLimitCode      = "BROWSER_NETWORK_LIMIT"
	browserCancelledCode         = "BROWSER_CANCELLED"
	browserValuesTooLargeCode    = "BROWSER_VALUES_TOO_LARGE"
	browserInputMissingCode      = "NODE_INPUT_VALIDATION_FAILED"
)

// Limits of the browser node.
const (
	defaultBrowserTimeoutMs = 120000
	maxBrowserTimeoutMs     = 600000
	// A download takes disk while the node runs, also when nobody keeps its content.
	maxBrowserDownloadBytes = 64 << 20
	maxBrowserSteps         = 200
	maxBrowserFiles         = 10
	maxBrowserFileBytes     = 1 << 20
	maxBrowserViewport      = 4096
	// What read steps saved is reported whole, because the next node reads it. The
	// limit is what a request node reports of a response body.
	maxBrowserValuesBytes = ReportedResponseBodyBytes
	// The errors of pages after these have no stack: 50 stacks would take 100 KiB of the event
	// that also has the pictures.
	maxBrowserErrorStacks = 10
	// The page writes its title and its address. This many characters of the title
	// and bytes of the address are reported, as saltimbanque does for its texts.
	maxBrowserText    = 2 << 10
	browserFileText   = "text"
	browserFileBase64 = "base64"
)

// Output names of the browser node.
const (
	browserOutputValues     = "values"
	browserOutputFinalURL   = "final_url"
	browserOutputTitle      = "title"
	browserOutputDurationMs = "duration_ms"
)

type browsersKey struct{}

// WithBrowsers returns ctx giving the browser nodes run on it a way to start
// Chromium. Without it they fail with BrowserNotEnabledCode.
func WithBrowsers(ctx context.Context, host *BrowserHost) context.Context {
	if host == nil {
		return ctx
	}
	return context.WithValue(ctx, browsersKey{}, host)
}

func browsersOf(ctx context.Context) *BrowserHost {
	host, _ := ctx.Value(browsersKey{}).(*BrowserHost)
	return host
}

// BrowserFile is a file that an upload step sends. Its content is part of the
// flow: a step never reads a file of the runner's host.
type BrowserFile struct {
	Filename    string `json:"filename"`
	ContentType string `json:"content_type,omitempty"`
	// Content is a template when Encoding is text, the default.
	Content  string `json:"content"`
	Encoding string `json:"encoding,omitempty"`
}

// BrowserNode runs steps in Chromium on a self-hosted runner whose operator
// enabled it, and in a Cloud job whose browser opens only public addresses. Each
// run gets its own browser, which ends with the node.
type BrowserNode struct {
	BaseNode

	Data BrowserData `json:"data"`
}

func (n *BrowserNode) GetData() BrowserData {
	return n.Data
}

// Validate rejects a configuration the node could never run.
func (n *BrowserNode) Validate() error {
	prefix := fmt.Sprintf("browser node %s", n.GetID())
	switch {
	case len(n.Data.Steps) == 0:
		return fmt.Errorf("%s: steps must have at least one step", prefix)
	case len(n.Data.Steps) > maxBrowserSteps:
		return fmt.Errorf("%s: %d steps, at most %d", prefix, len(n.Data.Steps), maxBrowserSteps)
	case browserPictureSteps(n.Data.Steps) > maxBrowserPictureSteps:
		return fmt.Errorf("%s: %d screenshot steps, at most %d", prefix, browserPictureSteps(n.Data.Steps),
			maxBrowserPictureSteps)
	case n.Data.TimeoutMs < 0 || n.Data.TimeoutMs > maxBrowserTimeoutMs:
		return fmt.Errorf("%s: timeout_ms (%d) must be between 1 and %d", prefix, n.Data.TimeoutMs, maxBrowserTimeoutMs)
	}
	if v := n.Data.Viewport; v != nil && (v.Width > maxBrowserViewport || v.Height > maxBrowserViewport) {
		return fmt.Errorf("%s: viewport %dx%d is larger than %d pixels on a side", prefix, v.Width, v.Height,
			maxBrowserViewport)
	}
	script := n.Data.Script()
	if err := script.Validate(); err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	if err := n.Data.validateSettings(); err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	// Valid steps that cannot be written to a flow file are too large for it.
	if _, err := steps.Marshal(script); err != nil {
		return fmt.Errorf("%s: the steps are larger than 1 MiB", prefix)
	}
	if err := n.validateFiles(); err != nil {
		return fmt.Errorf("%s: %w", prefix, err)
	}
	return nil
}

func (n *BrowserNode) validateFiles() error {
	if len(n.Data.Files) > maxBrowserFiles {
		return fmt.Errorf("%d files, at most %d", len(n.Data.Files), maxBrowserFiles)
	}
	for _, name := range slices.Sorted(maps.Keys(n.Data.Files)) {
		file := n.Data.Files[name]
		switch {
		case file.Filename == "" || strings.ContainsAny(file.Filename, "/\\\x00"):
			return fmt.Errorf("file %q needs a filename without a path", name)
		case file.Encoding != "" && file.Encoding != browserFileText && file.Encoding != browserFileBase64:
			return fmt.Errorf("file %q: encoding must be text or base64", name)
		case len(file.Content) > maxBrowserFileBytes:
			return fmt.Errorf("file %q is larger than %d bytes", name, maxBrowserFileBytes)
		}
		if file.Encoding == browserFileBase64 {
			if _, err := base64.StdEncoding.DecodeString(file.Content); err != nil {
				return fmt.Errorf("file %q is not valid base64", name)
			}
		}
	}
	for i, step := range n.Data.Steps {
		for _, name := range step.Files {
			if _, known := n.Data.Files[name]; !known {
				return fmt.Errorf("step %d uploads %q, which is not in files", i+1, name)
			}
		}
	}
	return nil
}

// InputSchema infers inputs from the template references in the steps and files.
func (n *BrowserNode) InputSchema() []string {
	references := map[string]bool{}
	for _, name := range n.Data.Script().References() {
		references[name] = true
	}
	inference := &SchemaInference{}
	for _, name := range inference.ExtractTemplateVariables(n.Data.Session) {
		references[name] = true
	}
	for _, file := range n.Data.Files {
		if file.Encoding != browserFileBase64 {
			for _, name := range inference.ExtractTemplateVariables(file.Content) {
				references[name] = true
			}
		}
	}
	maps.DeleteFunc(references, func(name string, _ bool) bool { return strings.HasPrefix(name, "$") })
	return slices.Sorted(maps.Keys(references))
}

// OutputSchema lists the node's outputs, and the outputs the node declares.
func (n *BrowserNode) OutputSchema() []string {
	schema := []string{browserOutputValues, browserOutputFinalURL, browserOutputTitle, browserOutputDurationMs}
	if n.Data.KeepSession {
		schema = append(schema, browserOutputSession)
	}
	for _, output := range n.GetOutputs() {
		schema = append(schema, output.Name)
	}
	return schema
}

// BrowserExecutionResult stores browser node execution data.
type BrowserExecutionResult struct {
	spi.BaseExecutionResult

	FinalURL       string              `json:"final_url"`
	Title          string              `json:"title"`
	BrowserVersion string              `json:"browser_version"`
	DurationMs     int64               `json:"duration_ms"`
	Steps          []steps.StepResult  `json:"steps"`
	Screenshots    []BrowserScreenshot `json:"screenshots,omitempty"`
	Pages          []steps.OpenedPage  `json:"pages,omitempty"`
	Dialogs        []steps.Dialog      `json:"dialogs,omitempty"`
	Downloads      []BrowserDownload   `json:"downloads,omitempty"`
	// PageErrors are those that failed a step, with fail_on_page_errors.
	PageErrors []steps.PageError `json:"page_errors,omitempty"`
	// Video is nil when the node asks for none, and when no step ran.
	Video *BrowserVideo `json:"video,omitempty"`

	// assertionCtx reads the outputs as a body. It is never serialized.
	assertionCtx extractors.ResponseContext
}

// AssertionContext exposes the outputs to the engine's assertion and output
// pass, as a response body. It is nil on a failure.
func (r *BrowserExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

func (n *BrowserNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startedAt := time.Now()
	values := &browserValues{ctx: ctx, resolver: newStepResolver(ctx), known: map[string]string{}}
	host, session, err := n.ready(ctx, values)
	if err != nil {
		return n.errorResult(ctx.Inputs, err, startedAt), err
	}
	release, err := host.acquire(ctx.Context())
	if err != nil {
		cancelled := spi.NewUserError(browserCancelledCode,
			"the run was cancelled while the step waited for a browser", nil)
		return n.errorResult(ctx.Inputs, cancelled, startedAt), cancelled
	}
	release = sync.OnceFunc(release)
	defer release()

	log.Debug().Str("nodeID", n.GetID()).Msg("Starting browser node execution")
	film := n.newFilm(ctx.Context(), host)
	defer film.remove()
	shelf := n.newDownloadShelf(ctx.Context())
	defer shelf.remove()
	result, failure := n.run(ctx, host, values, session, film, shelf)
	// The browser is gone, and its place is free while the files are on their way.
	release()
	if result == nil {
		return n.errorResult(ctx.Inputs, failure, startedAt), failure
	}
	result.DurationMs = (time.Since(startedAt) - film.waited()).Milliseconds()
	result.Video = film.send(ctx.Context())
	shelf.send(ctx.Context(), result.Downloads)
	if result.Outputs != nil {
		result.Outputs[browserOutputDurationMs] = result.DurationMs
	}
	if failure != nil {
		result.Fail(failure, failure.Code)
		return result, failure
	}
	result.assertionCtx = extractors.NewValueResponseContext(result.Outputs)
	log.Info().Str("nodeID", n.GetID()).Int64("durationMs", result.DurationMs).
		Msg("Browser node steps completed; deferring assertions/outputs to engine pass")
	return result, nil
}

// ready checks everything that can fail before a browser starts.
func (n *BrowserNode) ready(
	ctx spi.ExecutionContext, values *browserValues,
) (*BrowserHost, *saltimbanque.StorageState, error) {
	// First, because the report of a node that fails here has its inputs too.
	values.learnLogin(n.Data.HTTPCredentials)
	session, sessionErr := values.savedSession(n.GetID(), n.Data)
	host := browsersOf(ctx.Context())
	// A Cloud job never opens a private address, so neither does its browser.
	if clouddial.Job() && !host.publicOnly() {
		return nil, nil, spi.NewUserError(browserNeedsSelfHostedCode,
			"a browser step runs only on a self-hosted runner", nil)
	}
	if host == nil {
		return nil, nil, spi.NewUserError(
			BrowserNotEnabledCode,
			"this runner does not run browser steps; its operator enables them with ECHOPOINT_BROWSER_ENABLED=true",
			nil,
		)
	}
	if err := n.Validate(); err != nil {
		return nil, nil, spi.NewUserError(browserInputInvalidCode, err.Error(), nil)
	}
	for _, name := range n.InputSchema() {
		if _, exists := LookupPath(name, func(key string) (any, bool) {
			value, found := ctx.Inputs[key]
			return value, found
		}); !exists {
			return nil, nil, spi.NewUserError(browserInputMissingCode, "missing required input: "+name, nil)
		}
	}
	if err := values.checkFilledText(n.Data); err != nil {
		return nil, nil, spi.NewUserError(browserInputInvalidCode, err.Error(), nil)
	}
	if sessionErr != nil {
		return nil, nil, spi.NewUserError(browserInputInvalidCode, sessionErr.Error(), nil)
	}
	return host, session, nil
}

// run executes the steps in a browser of its own. The result is nil when no
// step could start.
func (n *BrowserNode) run(
	ctx spi.ExecutionContext, host *BrowserHost, values *browserValues, session *saltimbanque.StorageState,
	film *browserFilm, shelf *downloadShelf,
) (*BrowserExecutionResult, *spi.UserError) {
	if spent := host.network.err(); spent != nil { // by an earlier step
		return nil, browserError(ctx.Context(), spent, browserStartFailedCode)
	}
	limited, detach, cancel := host.network.within(ctx.Context())
	defer cancel()
	browser, err := host.launch(limited)
	if err != nil {
		return nil, browserError(ctx.Context(), host.network.instead(err), browserStartFailedCode)
	}
	defer host.close(n.GetID(), browser)
	script := n.Data.Script()
	if script.TimeoutMS == 0 {
		script.TimeoutMS = defaultBrowserTimeoutMs
	}
	options := append(script.ContextOptions(), saltimbanque.MaxDownload(maxBrowserDownloadBytes))
	if session != nil {
		options = append(options, saltimbanque.WithStorageState(session))
	}
	page, err := host.newPage(limited, browser, options)
	if err != nil {
		return nil, browserError(ctx.Context(), host.network.instead(err), browserStartFailedCode)
	}
	limit := time.Duration(script.TimeoutMS)*time.Millisecond + film.mayAdd(len(script.Steps))
	defer host.endAfter(limit, n.GetID(), browser)()

	// The page can show a secret that no step names, also one that a parallel node
	// learns during a step.
	defer redact.Watch(ctx.Context(), page.Context().AddSecrets)()

	// What the page shows when the steps end. It lives on while a video is converted, for up to two
	// minutes, and can take on another title or address then.
	end := sync.OnceValues(func() (string, string) {
		return pageTitle(ctx.Context(), page), pageAddress(page)
	})
	// Also when a step failed: then only to know what to mask in the report.
	keep := sync.OnceValues(func() (string, *spi.UserError) {
		if !n.Data.KeepSession {
			return "", nil
		}
		return n.keepSession(ctx.Context(), page)
	})
	// After the steps a page can go on and spend the budget, which is no failure of theirs.
	overLimit := sync.OnceValue(func() error {
		detach()
		return host.network.err()
	})
	report, runErr := film.run(limited, page, script, steps.Options{
		OnStep: func(step steps.StepResult) {
			isLast := step.Index == len(script.Steps)-1 && step.Status != steps.Running
			if isLast || step.Status == steps.Failed {
				_ = overLimit()
				end()
				_, _ = keep()
				film.stepsEnded()
			}
		},
		Resolve:             values.resolve,
		OpenFile:            func(name string) (saltimbanque.File, error) { return values.file(n.Data.Files[name]) },
		OnDownload:          n.downloadSaver(ctx.Context(), shelf),
		ScreenshotOnFailure: true,
		MaxScreenshots:      maxBrowserScreenshots,
		MaxScreenshotBytes:  maxBrowserScreenshotsPNG,
	})
	if spent := overLimit(); spent != nil {
		runErr = overNetworkLimit(report, runErr, spent)
	}
	title, address := end()
	kept, keepErr := keep()
	result, failure := n.result(ctx, page.Context().Browser().Version(), title, address, report, runErr)
	if failure == nil {
		failure = keepErr
	}
	if kept != "" && failure == nil {
		result.Outputs[browserOutputSession] = kept
	}
	return result, failure
}

// result reports what the steps did. It learns the secrets of the node first, because
// the texts of the page are cleaned with them.
func (n *BrowserNode) result(
	ctx spi.ExecutionContext, version, title, address string, report *steps.Result, runErr error,
) (*BrowserExecutionResult, *spi.UserError) {
	saved, tooLarge := n.savedValues(ctx.Context(), report.Values)
	findable := n.learnSecretOutputs(ctx.Context(), map[string]any{
		browserOutputValues: saved, browserOutputFinalURL: address, browserOutputTitle: title,
	})
	for i := maxBrowserErrorStacks; i < len(report.PageErrors); i++ {
		report.PageErrors[i].Stack = ""
	}
	hideCutTexts(ctx.Context(), report)
	title, address = redact.HideCut(ctx.Context(), title), redact.HideCut(ctx.Context(), address)
	failure := runFailure(ctx.Context(), runErr)
	if failure == nil {
		failure = tooLarge
	}
	unfindable := !findable || n.usesWithheldValue(ctx.Context()) || n.hasUnmaskedSession(ctx.Context())
	if unfindable {
		failure = withoutPageText(failure, runErr)
	}
	if unfindable || redact.Withheld(ctx.Context(), n.GetID()+"."+browserOutputValues) {
		redact.Seal(ctx.Context(), n.GetID())
		// By name too, for the next node that takes one of them, and for a loop. A declared
		// output is a part of the others.
		for _, name := range n.OutputSchema() {
			if name != browserOutputDurationMs {
				redact.Withhold(ctx.Context(), n.GetID(), name)
			}
		}
	}
	pictures := browserScreenshots(report.Screenshots, n.firstSafePicture(report.Steps), n.Data.Device != "")
	return &BrowserExecutionResult{
		NodeID:      n.GetID(),
		DisplayName: n.GetDisplayName(),
		NodeType:    spi.KindBrowser,
		Inputs:      ctx.Inputs,
		ExecutedAt:  time.Now(),
		Outputs: map[string]any{
			browserOutputValues: saved, browserOutputFinalURL: address, browserOutputTitle: title,
		},
		FinalURL:       address,
		Title:          title,
		BrowserVersion: version,
		Steps:          report.Steps,
		Screenshots:    pictures,
		Pages:          report.Pages,
		Dialogs:        report.Dialogs,
		Downloads:      browserDownloads(report.Downloads),
		PageErrors:     report.PageErrors,
	}, failure
}

// savedValues returns what the read steps saved. Over the limit the node fails and
// keeps none of it: a value that was cut would be a wrong value for the next node.
func (n *BrowserNode) savedValues(
	ctx context.Context, values map[string]steps.Value,
) (map[string]any, *spi.UserError) {
	saved, size := make(map[string]any, len(values)), 0
	for name, value := range values {
		saved[name] = value.Reveal()
		size += len(value.Reveal())
		if value.Secret() {
			redact.LearnOutput(ctx, n.GetID(), browserOutputValues, value.Reveal())
		}
	}
	if size > maxBrowserValuesBytes {
		message := fmt.Sprintf("the read steps saved %d bytes, at most %d together: read smaller elements",
			size, maxBrowserValuesBytes)
		return map[string]any{}, spi.NewUserError(browserValuesTooLargeCode, message, nil)
	}
	return saved, nil
}

// usesWithheldValue reports whether a step or a file names a secret output that is
// masked by name only, because its value is too short to be found.
func (n *BrowserNode) usesWithheldValue(ctx context.Context) bool {
	return slices.ContainsFunc(n.InputSchema(), func(name string) bool { return redact.Withheld(ctx, name) })
}

func (n *BrowserNode) hasSecretOutput() bool {
	return slices.ContainsFunc(n.GetOutputs(), func(output Output) bool { return output.Secret })
}

// learnSecretOutputs adds the values of the declared secret outputs to the
// redaction, also when the steps failed. It returns false when one cannot be found
// in the report: it is too short, or no step read it, and the page may have shown it.
func (n *BrowserNode) learnSecretOutputs(ctx context.Context, outputs map[string]any) bool {
	findable := true
	for _, output := range n.GetOutputs() {
		if !output.Secret {
			continue
		}
		var value any
		if output.Extractor != nil {
			value, _ = output.Extractor.Extract(extractors.NewValueResponseContext(outputs))
		}
		redact.LearnOutput(ctx, n.GetID(), output.Name, value)
		if value == nil || redact.Withheld(ctx, n.GetID()+"."+output.Name) {
			findable = false
		}
	}
	return findable
}

// firstSafePicture returns the first step whose picture can stay. A picture that is
// older than the read of a secret can show it. The value of a declared secret
// output can come from anywhere in the page, so its node keeps no picture, and so does a
// node that keeps its session.
func (n *BrowserNode) firstSafePicture(results []steps.StepResult) int {
	if n.hasSecretOutput() || n.Data.KeepSession {
		return len(results)
	}
	for i, result := range slices.Backward(results) {
		if step := n.Data.Steps[i]; step.Read != nil && step.Secret && result.Status != steps.NotRun {
			return i
		}
	}
	return 0
}

// hideCutTexts masks the first part of a secret where saltimbanque cut a text. It
// knows the secrets that steps name, and cuts texts of the page that hold others.
func hideCutTexts(ctx context.Context, report *steps.Result) {
	hide := func(text *string) { *text = redact.HideCut(ctx, *text) }
	for i := range report.Steps {
		hide(&report.Steps[i].Name)
		hide(&report.Steps[i].Target)
		hide(&report.Steps[i].Error)
		for j := range report.Steps[i].Warnings {
			hide(&report.Steps[i].Warnings[j])
		}
	}
	for i := range report.Pages {
		hide(&report.Pages[i].URL)
	}
	for i := range report.Dialogs {
		hide(&report.Dialogs[i].Message)
	}
	for i := range report.Downloads {
		hide(&report.Downloads[i].URL)
		hide(&report.Downloads[i].File)
	}
	for i := range report.PageErrors {
		hide(&report.PageErrors[i].Page)
		hide(&report.PageErrors[i].Message)
		hide(&report.PageErrors[i].URL)
		hide(&report.PageErrors[i].Stack)
	}
}

// withoutPageText keeps the code of a failure and the step, not the reason, which
// can quote the page.
func withoutPageText(failure *spi.UserError, err error) *spi.UserError {
	step, failed := errors.AsType[*steps.StepError](err)
	if failure == nil || !failed || isNetworkLimit(err) {
		return failure
	}
	return spi.NewUserError(failure.Code, fmt.Sprintf("step %d (%s) failed; the reason is left out, because it could "+
		"show a secret of this node that is too short or not known yet", step.Index+1, step.Verb), nil)
}

// runFailure is the error of a script that did not pass, or nil.
func runFailure(ctx context.Context, err error) *spi.UserError {
	switch {
	case err == nil:
		return nil
	case isNetworkLimit(err):
		return browserError(ctx, err, browserNetworkLimitCode)
	case errors.Is(err, saltimbanque.ErrExpectation):
		return browserError(ctx, err, browserExpectationFailedCode)
	case errors.Is(err, steps.ErrPageError):
		// Also when a click failed for a reason of its own: the message has both, and the error
		// of the page is often the cause.
		return browserError(ctx, err, browserPageErrorCode)
	}
	if _, failed := errors.AsType[*steps.StepError](err); failed {
		return browserError(ctx, err, browserStepFailedCode)
	}
	return browserError(ctx, err, browserInputInvalidCode)
}

const browserTitleTimeout = 2 * time.Second

// titleJS returns the start of the title. The page can replace every function and the
// title itself, but not what [] and length give for a plain text.
const titleJS = `(limit) => {
	const title = document.title;
	if (typeof title !== "string") return "";
	let start = "";
	for (let i = 0; i < limit && i < title.length; i++) start += title[i];
	return title.length > limit ? start + "…" : start;
}`

// pageTitle reads the title for the report. A page that does not answer has none. The
// page cuts it: a title of 100 MB must not reach the runner.
func pageTitle(ctx context.Context, page *saltimbanque.Page) string {
	ctx, cancel := context.WithTimeout(ctx, browserTitleTimeout)
	defer cancel()
	var title string
	if err := page.Evaluate(ctx, titleJS, &title, maxBrowserText); err != nil {
		return ""
	}
	// The page counts an emoji as two, so the cut can leave half of one.
	return strings.Replace(title, "\uFFFD"+redact.Ellipsis, redact.Ellipsis, 1)
}

func pageAddress(page *saltimbanque.Page) string {
	address := page.URL()
	if len(address) > maxBrowserText {
		address = strings.ToValidUTF8(address[:maxBrowserText], "") + redact.Ellipsis
	}
	return address
}

// browserValues gives the steps the values of the flow.
type browserValues struct {
	ctx      spi.ExecutionContext
	resolver *TemplateResolver
	known    map[string]string // by name: a {{$name}} has another value each time
}

// resolve returns the value of one {{name}}. It is secret when the run's
// redaction masks it, by value or by name, so that the driver keeps it out of its
// report and covers it in screenshots.
func (v *browserValues) resolve(name string) (string, bool, error) {
	text, known := v.known[name]
	if !known {
		if text = v.resolver.resolveText("{{{" + name + "}}}"); text == "{{{"+name+"}}}" {
			return "", false, fmt.Errorf("{{%s}} has no value", name)
		}
		v.known[name] = text
	}
	return text, redact.Hides(v.ctx.Context(), text) || redact.Withheld(v.ctx.Context(), name), nil
}

func (v *browserValues) file(file BrowserFile) (saltimbanque.File, error) {
	content := file.Content
	if file.Encoding == browserFileBase64 {
		decoded, err := base64.StdEncoding.DecodeString(content)
		if err != nil {
			return saltimbanque.File{}, errors.New("the content is not valid base64")
		}
		content = string(decoded)
	} else {
		content = v.resolver.resolveText(content)
	}
	return saltimbanque.File{Name: file.Filename, MIMEType: file.ContentType, Body: strings.NewReader(content)}, nil
}

// errorResult reports a step that started no page.
func (n *BrowserNode) errorResult(inputs map[string]any, err error, startedAt time.Time) spi.AnyResult {
	return &BrowserExecutionResult{
		BaseExecutionResult: failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindBrowser, Code: spi.ErrorCode(err), Message: spi.SafeErrorMessage(err),
		}),
		Steps:      []steps.StepResult{},
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
}
