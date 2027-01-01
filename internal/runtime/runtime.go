package runtime

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	configpkg "github.com/nanostack-dev/echopoint-runner/internal/config"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/pkg/dynamicvars"
	"github.com/nanostack-dev/echopoint-runner/pkg/engine"
	flowpkg "github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

type Runtime struct {
	config configpkg.Config
	client *controlplane.Client
	bootID uuid.UUID

	sem chan struct{}
	// responseBudget is shared by every Job this runtime runs.
	responseBudget *node.ResponseBudget
	// browsers runs browser nodes; nil when the operator did not enable them.
	browsers     *node.BrowserHost
	requestPacer *httpcall.Pacer
	// videosOpen ends when closeVideos is called: a stopping runner has no more time for uploads.
	videosOpen  context.Context //nolint:containedctx // it is the life of the runner, not of a call
	closeVideos context.CancelFunc
	// unrecorded says that the control plane deletes the run of the only Job when it
	// ends it, so that its heartbeat then finds no job.
	unrecorded bool
	// heartbeatNow asks for a heartbeat before the next regular one.
	heartbeatNow chan struct{}

	activeMu   sync.RWMutex
	active     map[uuid.UUID]*activeJob
	rejectedMu sync.RWMutex
	rejected   map[uuid.UUID]struct{}

	workers sync.WaitGroup
}

type activeJob struct {
	job       *controlplane.ClaimedJob
	startedAt time.Time
	// cancel stops the job's run; a rejected heartbeat calls it with errLeaseRejected.
	cancel context.CancelCauseFunc
}

var errLeaseRejected = errors.New("runner Job lease was rejected")

// New builds the long-lived runtime. browsers is nil on a runner whose operator
// did not enable browser nodes; otherwise every claim declares the capability.
func New(config configpkg.Config, browsers *node.BrowserHost) *Runtime {
	r := newRuntime(config, controlplane.NewRunnerClient(controlplane.Config{
		BaseURL:        config.BaseURL,
		OrganizationID: config.OrganizationID,
		RunnerAPIKey:   config.RunnerAPIKey,
		RequestTimeout: config.RequestTimeout,
		BashEnabled:    config.BashEnabled,
		BrowserEnabled: browsers != nil,
	}))
	r.browsers = browsers
	return r
}

func newRuntime(config configpkg.Config, client *controlplane.Client) *Runtime {
	videosOpen, closeVideos := context.WithCancel(context.Background())
	return &Runtime{
		config: config,
		client: client,
		bootID: uuid.Must(uuid.NewV7()),
		sem:    make(chan struct{}, config.MaxParallelFlows),

		responseBudget: node.NewResponseBudget(config.MaxBufferedResponseBytes),
		requestPacer:   httpcall.NewPacer(time.Duration(config.MsBetweenRequests) * time.Millisecond),
		active:         make(map[uuid.UUID]*activeJob),
		rejected:       make(map[uuid.UUID]struct{}),
		heartbeatNow:   make(chan struct{}, 1),
		videosOpen:     videosOpen,
		closeVideos:    closeVideos,
	}
}

func (r *Runtime) BootID() uuid.UUID {
	return r.bootID
}

func (r *Runtime) Run(ctx context.Context) error {
	log.Info().
		Str("runner_id", r.config.RunnerID).
		Str("boot_id", r.bootID.String()).
		Int("max_parallel_flows", r.config.MaxParallelFlows).
		Int("ms_between_requests", r.config.MsBetweenRequests).
		Int64("max_buffered_response_bytes", r.config.MaxBufferedResponseBytes).
		Bool("bash_enabled", r.config.BashEnabled).
		Bool("browser_enabled", r.browsers != nil).
		Msg("starting runner runtime")

	// The heartbeats outlive ctx: a stopping runner still holds the leases of
	// the runs it finishes, and the control plane takes back one not renewed.
	heartbeatCtx, stopHeartbeats := context.WithCancel(context.WithoutCancel(ctx))
	defer stopHeartbeats()
	heartbeatDone := make(chan error, 1)
	go func() {
		heartbeatDone <- r.runHeartbeatLoop(heartbeatCtx)
	}()

	r.closeVideosAfter(ctx)
	claimErr := r.runClaimLoop(ctx)
	r.waitForWorkers()
	stopHeartbeats()

	heartbeatErr := <-heartbeatDone
	if !errors.Is(claimErr, context.Canceled) {
		return claimErr
	}
	if heartbeatErr != nil && !errors.Is(heartbeatErr, context.Canceled) {
		return heartbeatErr
	}

	return nil
}

// The escalation thresholds keep a control plane redeploy at warn: 20 claims at
// the default 3s error backoff and 6 heartbeats at the default 10s interval each
// span about a minute.
const (
	claimFailureEscalationThreshold     = 20
	heartbeatFailureEscalationThreshold = 6
)

func controlPlaneFailureLevel(err error, consecutiveFailures, escalationThreshold int) zerolog.Level {
	if controlplane.IsTransient(err) && consecutiveFailures < escalationThreshold {
		return zerolog.WarnLevel
	}
	return zerolog.ErrorLevel
}

func (r *Runtime) runClaimLoop(ctx context.Context) error {
	consecutiveFailures := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err := r.acquireSlot(ctx); err != nil {
			return err
		}

		claimStartedAt := time.Now()
		log.Info().
			Str("runner_id", r.config.RunnerID).
			Str("boot_id", r.bootID.String()).
			Str("organization_id", r.config.OrganizationID).
			Int("max_parallel_flows", r.config.MaxParallelFlows).
			Msg("waiting for runner job via long poll")

		claimedJob, err := r.client.ClaimNext(ctx, controlplane.ClaimNextRequest{
			RunnerID:         r.config.RunnerID,
			BootID:           r.bootID,
			MaxParallelFlows: r.config.MaxParallelFlows,
			Labels:           r.config.Labels,
		})
		if err != nil {
			r.releaseSlot()
			if waitErr := r.waitAfterUnclaimedPoll(ctx, err, &consecutiveFailures, claimStartedAt); waitErr != nil {
				return waitErr
			}
			continue
		}

		consecutiveFailures = 0
		startedAt := time.Now().UTC()
		jobState := &activeJob{
			job:       claimedJob,
			startedAt: startedAt,
		}
		r.storeActiveJob(jobState)
		log.Info().
			Str("job_id", claimedJob.JobID.String()).
			Str("execution_id", claimedJob.ExecutionID.String()).
			Str("flow_id", claimedJob.FlowID.String()).
			Dur("poll_duration", time.Since(claimStartedAt)).
			Time("lease_expires_at", claimedJob.LeaseExpiresAt).
			Msg("claimed runner job")

		r.workers.Go(func() {
			_, _ = r.executeClaimedJob(context.Background(), jobState)
		})
	}
}

func (r *Runtime) waitAfterUnclaimedPoll(
	ctx context.Context,
	claimErr error,
	consecutiveFailures *int,
	claimStartedAt time.Time,
) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if errors.Is(claimErr, controlplane.ErrNoJobAvailable) {
		*consecutiveFailures = 0
		log.Info().
			Dur("poll_duration", time.Since(claimStartedAt)).
			Dur("idle_backoff", r.config.IdleBackoff).
			Msg("runner long poll returned no job")
		return sleepContext(ctx, r.config.IdleBackoff)
	}

	*consecutiveFailures++
	log.WithLevel(controlPlaneFailureLevel(claimErr, *consecutiveFailures, claimFailureEscalationThreshold)).
		Err(claimErr).
		Str("runner_id", r.config.RunnerID).
		Str("boot_id", r.bootID.String()).
		Str("organization_id", r.config.OrganizationID).
		Int("consecutive_failures", *consecutiveFailures).
		Dur("poll_duration", time.Since(claimStartedAt)).
		Msg("failed to claim runner job")
	return sleepContext(ctx, r.config.ErrorBackoff)
}

type Outcome struct {
	Status       string
	Result       *spi.FlowExecutionResult
	ErrorMessage *string
	// DiscardError tells why the control plane could still hold an unrecorded run.
	DiscardError error
}

const (
	jobStatusFailed    = "failed"
	jobStatusCompleted = "completed"
)

// RunOne executes a Job already claimed by a short-lived caller and then exits.
func RunOne(
	ctx context.Context,
	config configpkg.Config,
	jobToken string,
	bootID uuid.UUID,
	job *controlplane.ClaimedJob,
	browsers *node.BrowserHost,
) (Outcome, error) {
	r, active := newOneShot(config, jobToken, bootID, job, browsers)
	stopHeartbeats := r.startHeartbeats(ctx)
	defer stopHeartbeats()
	return r.executeClaimedJob(ctx, active)
}

// newOneShot is the runtime of a short-lived caller, with its only Job.
func newOneShot(
	config configpkg.Config,
	jobToken string,
	bootID uuid.UUID,
	job *controlplane.ClaimedJob,
	browsers *node.BrowserHost,
) (*Runtime, *activeJob) {
	r := newRuntime(config, controlplane.NewJobClient(config.BaseURL, jobToken, config.RequestTimeout))
	r.browsers = browsers
	r.bootID = bootID
	if job.JobToken == "" {
		job.JobToken = jobToken
	}
	active := &activeJob{job: job, startedAt: time.Now().UTC()}
	r.storeActiveJob(active)
	return r, active
}

// startHeartbeats renews the leases until ctx ends or the returned function is
// called, which waits for the last heartbeat.
func (r *Runtime) startHeartbeats(ctx context.Context) func() {
	heartbeatCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- r.runHeartbeatLoop(heartbeatCtx) }()
	return func() {
		stop()
		<-done
	}
}

func (r *Runtime) executeClaimedJob(ctx context.Context, active *activeJob) (Outcome, error) {
	defer r.releaseSlot()
	return r.executeInSlot(ctx, active)
}

// executeInSlot runs a Job in a slot that the caller holds.
func (r *Runtime) executeInSlot(ctx context.Context, active *activeJob) (Outcome, error) {
	defer r.removeActiveJob(active.job.JobID)
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r.cancelOnRejection(active, cancel)
	reporter := newJobEventReporter(
		r.client, active.job, r.config.RunnerID, r.bootID, r.config.RequestTimeout, r.requestHeartbeat,
	)
	defer reporter.Close()

	files := jobFiles{
		client:   r.client,
		jobID:    active.job.JobID,
		runnerID: r.config.RunnerID,
		bootID:   r.bootID,
		open:     r.videosOpen,
	}
	result, execErr := r.runFlow(ctx, active.job, reporter, BrowserFiles{Videos: files, Store: files})
	if execErr != nil {
		errorMsg, errorCode := failureOf(result, execErr)
		flushBeforeCompletion(active, reporter, "failed to flush runner progress before failed completion")
		completeErr := r.completeWithFailure(active, reporter, execErr, errorMsg, errorCode)
		return Outcome{Status: jobStatusFailed, Result: result, ErrorMessage: &errorMsg}, completeErr
	}

	payload, err := controlplane.FlowExecutionResultToPayload(result)
	if err != nil {
		message := fmt.Sprintf("encode execution result: %v", err)
		completeErr := r.completeWithFailure(active, reporter, err, message, nil)
		return Outcome{Status: jobStatusFailed, Result: result, ErrorMessage: &message}, completeErr
	}
	flushBeforeCompletion(active, reporter, "failed to flush runner progress before completion")
	if r.isRejected(active.job.JobID) {
		log.Warn().
			Str("job_id", active.job.JobID.String()).
			Msg("skipping completion for rejected runner job")
		return Outcome{Status: jobStatusFailed, Result: result}, errLeaseRejected
	}

	completedAt := time.Now().UTC()
	if completeErr := r.completeJob(active.job, controlplane.CompleteJobRequest{
		RunnerID:          r.config.RunnerID,
		BootID:            r.bootID,
		Status:            jobStatusCompleted,
		StartedAt:         active.startedAt,
		CompletedAt:       completedAt,
		DurationMs:        completedAt.Sub(active.startedAt).Milliseconds(),
		Result:            &payload,
		LastEventSequence: reporter.LastSequencePtr(),
	}); completeErr != nil {
		log.WithLevel(reportLevel(completeErr)).Err(completeErr).Str("job_id", active.job.JobID.String()).
			Msg("failed to complete runner job")
		return Outcome{Status: jobStatusCompleted, Result: result}, completeErr
	}

	log.Info().
		Str("job_id", active.job.JobID.String()).
		Str("execution_id", active.job.ExecutionID.String()).
		Int64("duration_ms", completedAt.Sub(active.startedAt).Milliseconds()).
		Msg("runner job completed")
	return Outcome{Status: jobStatusCompleted, Result: result}, nil
}

// runFlow parses the definition of the job and runs it. What the run reports goes
// to observer and files only.
func (r *Runtime) runFlow(
	ctx context.Context,
	job *controlplane.ClaimedJob,
	observer engine.ExecutionObserver,
	files BrowserFiles,
) (*spi.FlowExecutionResult, error) {
	flowDef, err := flowpkg.ParseFromJSONWithOptions(job.FlowDefinition, flowpkg.ParseOptions{
		AllowedInitialInputKeys: sortedInputKeys(job.Inputs),
		AllowInputNodes:         true,
		AllowOutputNodes:        true,
	})
	if err != nil {
		return nil, spi.NewUserError("FLOW_DEFINITION_INVALID", "parse flow definition", err)
	}
	return runner.Run(*flowDef, job.Inputs,
		runner.WithObserver(observer),
		runner.WithReferencedFlows(job.ReferencedFlows),
		runner.WithDynamicVars(dynamicvars.New(job.ExecutionID.String())),
		runner.WithSecretInputKeys(job.SecretInputKeys),
		runner.WithSecretTexts(job.ReplacedSecrets),
		runner.WithContext(node.WithSlotLender(
			httpcall.WithPacer(jobContext(ctx, job), r.requestPacer), r.slotLender(job))),
		runner.WithHTTPCallLimit(job.MaxHTTPCallsPerExecution),
		runner.WithMaxResponseBytes(r.config.MaxResponseBytes),
		runner.WithResponseBudget(r.responseBudget),
		runner.WithBashEnabled(r.config.BashEnabled),
		runner.WithBrowsers(r.browsers),
		runner.WithBrowserVideos(files.Videos),
		runner.WithBrowserDownloads(files.Downloads),
		runner.WithBrowserDownloadStore(files.Store),
		runner.WithHTTPCallObserver(callLogger(r.config.OrganizationID, job)),
	)
}

// failureOf is the message and the code to report for a run that failed with err.
func failureOf(result *spi.FlowExecutionResult, err error) (string, *string) {
	if result == nil {
		return err.Error(), nil
	}
	if result.ErrorMsg != nil && *result.ErrorMsg != "" {
		return *result.ErrorMsg, result.ErrorCode
	}
	return err.Error(), result.ErrorCode
}

// jobContext carries the job token and trace context to nodes that call the
// control plane for this job. Nodes that call target URLs never read them.
func jobContext(ctx context.Context, job *controlplane.ClaimedJob) context.Context {
	return spi.WithTraceContext(spi.WithJobToken(ctx, job.JobToken), job.TraceContext)
}

func sortedInputKeys(inputs map[string]any) []string {
	keys := make([]string, 0, len(inputs))
	for key := range inputs {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (r *Runtime) completeWithFailure(
	active *activeJob,
	reporter *jobEventReporter,
	cause error,
	errorMsg string,
	errorCode *string,
) error {
	if r.isRejected(active.job.JobID) {
		log.Warn().
			Str("job_id", active.job.JobID.String()).
			Msg("skipping failure completion for rejected runner job")
		return errLeaseRejected
	}

	completedAt := time.Now().UTC()
	err := r.completeJob(active.job, controlplane.CompleteJobRequest{
		RunnerID:          r.config.RunnerID,
		BootID:            r.bootID,
		Status:            jobStatusFailed,
		StartedAt:         active.startedAt,
		CompletedAt:       completedAt,
		DurationMs:        completedAt.Sub(active.startedAt).Milliseconds(),
		ErrorMessage:      &errorMsg,
		ErrorCode:         errorCode,
		LastEventSequence: reporter.LastSequencePtr(),
	})
	if err != nil {
		log.WithLevel(reportLevel(err)).Err(err).Str("job_id", active.job.JobID.String()).
			Msg("failed to report runner job failure")
		return err
	}

	log.WithLevel(jobFailureLevel(cause)).
		Str("job_id", active.job.JobID.String()).
		Str("execution_id", active.job.ExecutionID.String()).
		Str("error_code", spi.ErrorCode(cause)).
		Str("error_message", errorMsg).
		Msg("runner job failed")
	return nil
}

// jobFailureLevel logs a failure the flow author caused, such as a definition that
// does not parse, at warn: the outcome is already reported on the execution.
func jobFailureLevel(cause error) zerolog.Level {
	if _, ok := spi.AsUserError(cause); ok {
		return zerolog.WarnLevel
	}
	return zerolog.ErrorLevel
}

// requestHeartbeat makes the heartbeat loop ask at once which Jobs the runner
// still holds. A request that already waits covers this one.
func (r *Runtime) requestHeartbeat() {
	select {
	case r.heartbeatNow <- struct{}{}:
	default:
	}
}

func (r *Runtime) runHeartbeatLoop(ctx context.Context) error {
	ticker := time.NewTicker(r.config.HeartbeatInterval)
	defer ticker.Stop()
	consecutiveFailures := 0

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		case <-r.heartbeatNow:
		}

		jobIDs := r.activeJobIDs()
		if len(jobIDs) == 0 {
			continue
		}

		results, err := r.client.Heartbeat(ctx, controlplane.HeartbeatRequest{
			RunnerID:         r.config.RunnerID,
			BootID:           r.bootID,
			MaxParallelFlows: r.config.MaxParallelFlows,
			JobIDs:           jobIDs,
		})
		if controlplane.IsJobTokenRefused(err) || r.unrecorded && controlplane.IsRunOver(err) {
			log.Warn().Err(err).Msg("the control plane ended the run")
			for _, jobID := range jobIDs {
				r.markJobRejected(jobID)
			}
			continue
		}
		if err != nil {
			consecutiveFailures++
			log.WithLevel(controlPlaneFailureLevel(err, consecutiveFailures, heartbeatFailureEscalationThreshold)).
				Err(err).
				Int("consecutive_failures", consecutiveFailures).
				Msg("runner heartbeat failed")
			continue
		}
		consecutiveFailures = 0

		for _, result := range results {
			if result.Status == "rejected" {
				log.Warn().Str("job_id", result.JobID.String()).Msg("runner heartbeat rejected claimed job")
				r.markJobRejected(result.JobID)
			}
		}
	}
}

// completionRetryBudget bounds the retries of the final progress flush and,
// separately, of the completion, across a control-plane redeploy or rate limit.
// Each attempt keeps its own RequestTimeout. The heartbeat loop renews the lease
// until completion returns, but the control plane refuses a completion once the
// lease has expired, so a full outage longer than the lease TTL still loses it.
const completionRetryBudget = 60 * time.Second

// reportLevel is the level of a failed progress flush or completion: warn when
// the control plane deleted the job during the run, since nothing is lost that
// anyone still waits for; error for every other failure.
func reportLevel(err error) zerolog.Level {
	if controlplane.IsJobGone(err) {
		return zerolog.WarnLevel
	}
	return zerolog.ErrorLevel
}

// flushBeforeCompletion sends the job's remaining progress events, which the
// control plane requires before it accepts the completion.
func flushBeforeCompletion(active *activeJob, reporter *jobEventReporter, failureMessage string) {
	ctx, cancel := context.WithTimeout(context.Background(), completionRetryBudget)
	defer cancel()
	if flushErr := reporter.FlushWithRetry(ctx); flushErr != nil {
		log.WithLevel(reportLevel(flushErr)).Err(flushErr).Str("job_id", active.job.JobID.String()).Msg(failureMessage)
	}
}

func (r *Runtime) completeJob(job *controlplane.ClaimedJob, request controlplane.CompleteJobRequest) error {
	traced := spi.WithTraceContext(context.Background(), job.TraceContext)
	ctx, cancel := context.WithTimeout(traced, completionRetryBudget)
	defer cancel()

	return r.client.Complete(ctx, job.JobID, request)
}

func (r *Runtime) acquireSlot(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case r.sem <- struct{}{}:
		return nil
	}
}

func (r *Runtime) releaseSlot() {
	select {
	case <-r.sem:
	default:
	}
}

func (r *Runtime) storeActiveJob(job *activeJob) {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()

	r.active[job.job.JobID] = job
}

// cancelOnRejection registers the job's cancel for markJobRejected, and cancels
// at once when a heartbeat rejected the job before its run started.
func (r *Runtime) cancelOnRejection(active *activeJob, cancel context.CancelCauseFunc) {
	r.activeMu.Lock()
	active.cancel = cancel
	r.activeMu.Unlock()

	if r.isRejected(active.job.JobID) {
		cancel(errLeaseRejected)
	}
}

func (r *Runtime) markJobRejected(jobID uuid.UUID) {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()

	// A job that is no longer active already finished: removeActiveJob has
	// cleared its entries, and recording it here would keep it forever.
	active, ok := r.active[jobID]
	if !ok {
		return
	}
	// Record the rejection before cancelling: the cancelled run checks
	// isRejected right away, and must not send a completion for a lease the
	// control plane already took back.
	r.rejectedMu.Lock()
	r.rejected[jobID] = struct{}{}
	r.rejectedMu.Unlock()

	if active.cancel != nil {
		active.cancel(errLeaseRejected)
	}
	delete(r.active, jobID)
}

func (r *Runtime) isRejected(jobID uuid.UUID) bool {
	r.rejectedMu.RLock()
	defer r.rejectedMu.RUnlock()

	_, ok := r.rejected[jobID]
	return ok
}

func (r *Runtime) removeActiveJob(jobID uuid.UUID) {
	r.activeMu.Lock()
	defer r.activeMu.Unlock()

	delete(r.active, jobID)

	r.rejectedMu.Lock()
	defer r.rejectedMu.Unlock()

	delete(r.rejected, jobID)
}

func (r *Runtime) activeJobIDs() []uuid.UUID {
	r.activeMu.RLock()
	defer r.activeMu.RUnlock()

	jobIDs := make([]uuid.UUID, 0, len(r.active))
	for jobID := range r.active {
		jobIDs = append(jobIDs, jobID)
	}

	return jobIDs
}

func (r *Runtime) waitForWorkers() {
	workersDone := make(chan struct{})
	go func() {
		defer close(workersDone)
		r.workers.Wait()
	}()

	if r.config.ShutdownGracePeriod <= 0 {
		<-workersDone
		return
	}

	timer := time.NewTimer(r.config.ShutdownGracePeriod)
	defer timer.Stop()

	select {
	case <-workersDone:
	case <-timer.C:
		log.Warn().Dur("shutdown_grace_period", r.config.ShutdownGracePeriod).Msg("shutdown grace period elapsed")
	}
}

func sleepContext(ctx context.Context, duration time.Duration) error {
	timer := time.NewTimer(duration)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
