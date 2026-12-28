// Package runner is the single entrypoint for executing a flow. Every transport
// — the in-process cloud control plane, the self-hosted job runner, and the
// ephemeral CLI — drives execution through Run so the orchestration (input
// merge, referenced-flow module resolution, engine wiring) lives in exactly one
// place. Transports differ only in their Observer (where progress events go) and
// in how they serialize the returned result.
package runner

import (
	"context"
	"maps"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Options configures a Run. Use the With* helpers; the zero value runs with a
// no-op observer, no referenced flows, and no dynamic variables.
type Options struct {
	Observer        engine.ExecutionObserver
	ReferencedFlows flow.ReferencedFlowRegistry
	DynamicVars     spi.DynamicResolver
	Ctx             context.Context
	// TimeLimit ends the run, and CleanupGrace is how much longer its always
	// steps may take.
	TimeLimit       time.Duration
	CleanupGrace    time.Duration
	Middleware      []engine.Middleware
	SecretInputKeys []string
	SecretTexts     []string
	HTTPCallLimit   int
	// MaxResponseBytes bounds each response body a request node reads.
	MaxResponseBytes int64
	// ResponseBudget bounds the response bodies held at once across every run
	// sharing it.
	ResponseBudget *node.ResponseBudget
	// BashEnabled lets the run's bash nodes run. Off, they fail with
	// node.BashNotEnabledCode.
	BashEnabled bool
	// Browsers runs the run's browser nodes. Nil, they fail with
	// node.BrowserNotEnabledCode.
	Browsers *node.BrowserHost
	// BrowserVideos is where the videos of the run's browser nodes go. Nil, they record none.
	BrowserVideos node.BrowserVideos
	// BrowserDownloads is where the files that its browser nodes download go. Nil, their content
	// is dropped.
	BrowserDownloads node.BrowserDownloads
	// BrowserDownloadStore keeps the files that the pages download for others to read. Nil keeps none.
	BrowserDownloadStore node.BrowserDownloadStore
	// HTTPCallObserver receives every outbound HTTP call of the run.
	HTTPCallObserver httpcall.Observer
}

// Option mutates Options.
type Option func(*Options)

// WithObserver streams progress/terminal events to obs (SSE+DB for cloud, job
// events for self-hosted, none for ephemeral).
func WithObserver(obs engine.ExecutionObserver) Option {
	return func(o *Options) { o.Observer = obs }
}

// WithReferencedFlows supplies the child flow definitions module nodes execute
// without calling back to the control plane.
func WithReferencedFlows(refs flow.ReferencedFlowRegistry) Option {
	return func(o *Options) { o.ReferencedFlows = refs }
}

// WithDynamicVars enables {{$name}} dynamic variable resolution.
func WithDynamicVars(d spi.DynamicResolver) Option {
	return func(o *Options) { o.DynamicVars = d }
}

// WithContext propagates a request-scoped context to every node execution
// (cancellation + deadlines). Defaults to context.Background().
func WithContext(ctx context.Context) Option {
	return func(o *Options) { o.Ctx = ctx }
}

// WithTimeLimit ends the run after limit, and gives its always steps, such as a
// rollback, up to cleanupGrace more. A step the limit cuts fails, and so does the
// run. Cancelling the WithContext context stops the run and its cleanup at any
// time. Zero or less sets no limit.
func WithTimeLimit(limit, cleanupGrace time.Duration) Option {
	return func(o *Options) { o.TimeLimit, o.CleanupGrace = limit, cleanupGrace }
}

// WithMiddleware wraps each node's execution (outermost first). Use Retry
// or any custom engine.Middleware.
func WithMiddleware(middleware ...engine.Middleware) Option {
	return func(o *Options) { o.Middleware = append(o.Middleware, middleware...) }
}

// WithSecretInputKeys names the inputs whose values are secret. Their values are
// masked in every result and progress event the run reports.
func WithSecretInputKeys(keys []string) Option {
	return func(o *Options) { o.SecretInputKeys = keys }
}

// WithSecretTexts masks more texts as secret, which are not the value of an input.
func WithSecretTexts(texts []string) Option {
	return func(o *Options) { o.SecretTexts = texts }
}

// WithHTTPCallLimit refuses the HTTP call past limit: the node that would send
// it fails with httpcall.LimitExceededCode. Zero or less records every call
// without refusing.
func WithHTTPCallLimit(limit int) Option {
	return func(o *Options) { o.HTTPCallLimit = limit }
}

// WithMaxResponseBytes fails a request node whose response body is larger than
// limit with node.ResponseTooLargeCode. Zero or less keeps
// node.DefaultMaxResponseBytes.
func WithMaxResponseBytes(limit int64) Option {
	return func(o *Options) { o.MaxResponseBytes = limit }
}

// WithResponseBudget makes the run's request nodes reserve their response
// bodies from budget, which runs sharing it hold together. Nil sets no bound.
func WithResponseBudget(budget *node.ResponseBudget) Option {
	return func(o *Options) { o.ResponseBudget = budget }
}

// WithBashEnabled lets the run's `bash` nodes run a shell command on this host.
// Without it a bash node fails with node.BashNotEnabledCode. Only a runner
// whose operator opted in sets it: the self-hosted runtime passes
// ECHOPOINT_BASH_ENABLED here.
func WithBashEnabled(enabled bool) Option {
	return func(o *Options) { o.BashEnabled = enabled }
}

// WithBrowsers lets the run's `browser` nodes start Chromium on this host.
// Without it, or with nil, a browser node fails with node.BrowserNotEnabledCode.
// Only a runner whose operator opted in sets it: the self-hosted runtime passes
// the host it built from ECHOPOINT_BROWSER_ENABLED.
func WithBrowsers(host *node.BrowserHost) Option {
	return func(o *Options) { o.Browsers = host }
}

// WithBrowserVideos gives the run's `browser` nodes a place for their videos. Without it they
// record nothing, and a result whose node asks for a video says that it is unavailable.
func WithBrowserVideos(place node.BrowserVideos) Option {
	return func(o *Options) { o.BrowserVideos = place }
}

// WithBrowserDownloads gives the run's `browser` nodes a place for the files that their pages
// download. Without it the result has their name, address and size, and the content is dropped.
func WithBrowserDownloads(place node.BrowserDownloads) Option {
	return func(o *Options) { o.BrowserDownloads = place }
}

// WithBrowserDownloadStore gives the run's `browser` nodes a store where others can read the files
// that their pages download. The result says which ones it has, and why it has not the others.
func WithBrowserDownloadStore(store node.BrowserDownloadStore) Option {
	return func(o *Options) { o.BrowserDownloadStore = store }
}

// WithHTTPCallObserver reports every outbound HTTP call the run's nodes send
// (redirects, retries and nested flows included) to observer when the call
// finishes. A Cloud worker logs them so the targets of a run can be audited.
func WithHTTPCallObserver(observer httpcall.Observer) Option {
	return func(o *Options) { o.HTTPCallObserver = observer }
}

// Run executes flowDef. It overlays inputs on the flow's declared InitialInputs
// (inputs win), resolves referenced flows into the module resolver, and runs the
// engine. The returned result is the single source of truth; callers serialize
// it as their transport requires.
//
// Run is also the boundary where secret values are masked: everything the
// engine hands back — the flow result and every progress event — passes through
// the redactor before any caller sees it. The redactor starts with the secret
// input values and learns each secret output value as a node extracts it.
//
// Every HTTP call of the run counts against the limit set by
// WithHTTPCallLimit, whichever node or nested flow sends it.
func Run(flowDef flow.Flow, inputs map[string]any, opts ...Option) (*spi.FlowExecutionResult, error) {
	options := Options{Observer: engine.NoopObserver{}}
	for _, opt := range opts {
		opt(&options)
	}

	mergedInputs := MergeInputs(flowDef.InitialInputs, inputs)
	redactor := runtimeRedactor(mergedInputs, options.SecretInputKeys, options.ReferencedFlows)
	redactor.LearnSecret(options.SecretTexts...)

	ctx := options.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	if options.TimeLimit > 0 {
		cleanupCtx, cancelCleanup := context.WithTimeout(ctx, options.TimeLimit+max(options.CleanupGrace, 0))
		defer cancelCleanup()
		runCtx, cancelRun := context.WithTimeout(cleanupCtx, options.TimeLimit)
		defer cancelRun()
		ctx = engine.WithCleanupContext(runCtx, cleanupCtx)
	}
	ctx = redact.WithLearner(ctx, redactor)
	ctx = node.WithMaxResponseBytes(ctx, options.MaxResponseBytes)
	ctx = node.WithResponseBudget(ctx, options.ResponseBudget)
	ctx = node.WithBashEnabled(ctx, options.BashEnabled)
	ctx = node.WithBrowsers(ctx, options.Browsers)
	ctx = node.WithBrowserVideos(ctx, options.BrowserVideos)
	ctx = node.WithBrowserDownloads(ctx, options.BrowserDownloads)
	ctx = node.WithBrowserDownloadStore(ctx, options.BrowserDownloadStore)
	if observer := options.HTTPCallObserver; observer != nil {
		ctx = httpcall.WithObserver(ctx, func(call httpcall.Event) {
			// A host or path template can hold a secret value, as in a result.
			call.Host = redactor.Text(call.Host)
			call.PathTemplate = redactor.Text(call.PathTemplate)
			observer(call)
		})
	}

	result, err := engine.ExecuteFlowDefinition(flowDef, mergedInputs, &engine.Options{
		Observer:       redactingObserver{inner: options.Observer, redactor: redactor},
		ModuleResolver: ModuleResolver(options.ReferencedFlows),
		DynamicVars:    options.DynamicVars,
		Ctx:            httpcall.WithLimiter(ctx, httpcall.NewLimiter(options.HTTPCallLimit)),
		Middleware:     options.Middleware,
	})
	return redactor.FlowResult(result), redactor.Error(err)
}

func runtimeRedactor(
	inputs map[string]any,
	secretInputKeys []string,
	referencedFlows flow.ReferencedFlowRegistry,
) *redact.Redactor {
	sources := make([]redact.Source, 0, len(referencedFlows)+1)
	sources = append(sources, redact.Source{Inputs: inputs, SecretKeys: secretInputKeys})
	for _, referencedFlow := range referencedFlows {
		sources = append(sources, redact.Source{
			Inputs:     referencedFlow.InputOverrides,
			SecretKeys: referencedFlow.SecretInputKeys,
		})
	}
	if redactor := redact.NewFromSources(sources...); redactor != nil {
		return redactor
	}
	// A run without secret inputs can still learn secret output values.
	return &redact.Redactor{}
}

// redactingObserver masks secret values in the results carried by progress
// events, which leave the runner before Run returns.
type redactingObserver struct {
	inner    engine.ExecutionObserver
	redactor *redact.Redactor
}

func (o redactingObserver) FlowStarted(evt engine.FlowStartedEvent) {
	o.inner.FlowStarted(evt)
}

func (o redactingObserver) NodeStarted(evt engine.NodeStartedEvent) {
	o.inner.NodeStarted(evt)
}

func (o redactingObserver) NodeFinished(evt engine.NodeFinishedEvent) {
	evt.Result = o.redactor.Result(evt.Result)
	o.inner.NodeFinished(evt)
}

func (o redactingObserver) FlowFinished(evt engine.FlowFinishedEvent) {
	evt.Result = o.redactor.FlowResult(evt.Result)
	o.inner.FlowFinished(evt)
}

// MergeInputs overlays override onto base, returning a new map. base values fill
// keys the caller did not provide (e.g. flow-declared defaults); override wins.
func MergeInputs(base, override map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(override))
	maps.Copy(merged, base)
	maps.Copy(merged, override)
	return merged
}

type referencedFlowResolver struct {
	flows map[string]spi.ResolvedModuleFlow
}

func (r referencedFlowResolver) ResolveFlow(flowID string) (spi.ResolvedModuleFlow, bool) {
	resolved, ok := r.flows[flowID]
	return resolved, ok
}

// ModuleResolver builds a spi.ModuleResolver from referenced flows. Returns nil
// when there are none, which the engine treats as "no module targets". This is
// the single implementation; it replaces the copies that lived in the cloud,
// self-hosted, and ephemeral transports.
func ModuleResolver(refs flow.ReferencedFlowRegistry) spi.ModuleResolver {
	if len(refs) == 0 {
		return nil
	}
	resolved := make(map[string]spi.ResolvedModuleFlow, len(refs))
	for flowID, ref := range refs {
		resolved[flowID] = spi.ResolvedModuleFlow{
			FlowDefinition: ref.FlowDefinition,
			InputOverrides: maps.Clone(ref.InputOverrides),
		}
	}
	return referencedFlowResolver{flows: resolved}
}
