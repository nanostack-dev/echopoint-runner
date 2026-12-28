// Package jobrunner runs one claimed Job using the same executor and reporter
// as the long-lived Self-hosted runner.
package jobrunner

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/nanostack-dev/echopoint-runner/internal/config"
	"github.com/nanostack-dev/echopoint-runner/internal/controlplane"
	"github.com/nanostack-dev/echopoint-runner/internal/runtime"
	"github.com/nanostack-dev/echopoint-runner/pkg/flow"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

type Job struct {
	JobID           uuid.UUID                   `json:"job_id"`
	ExecutionID     uuid.UUID                   `json:"execution_id"`
	FlowID          uuid.UUID                   `json:"flow_id"`
	LeaseExpiresAt  time.Time                   `json:"lease_expires_at"`
	FlowDefinition  json.RawMessage             `json:"flow_definition"`
	Inputs          map[string]any              `json:"inputs"`
	SecretInputKeys []string                    `json:"secret_input_keys,omitempty"`
	ReferencedFlows flow.ReferencedFlowRegistry `json:"referenced_flows,omitempty"`
	// MaxHTTPCallsPerExecution is the HTTP call limit; zero records without one.
	MaxHTTPCallsPerExecution int `json:"max_http_calls_per_execution,omitempty"`
	// TraceContext is the claim's W3C trace context, sent on the Job's control-plane calls.
	TraceContext spi.TraceContext `json:"trace_context"`

	// replacedSecrets are the secrets of the claim that ReplaceInputs took out. The
	// result can still hold them, for example in an address that contains one.
	replacedSecrets []string
}

type Config struct {
	BaseURL   string
	JobToken  string
	RunnerID  string
	BootID    uuid.UUID
	Timeout   time.Duration
	Heartbeat time.Duration
	// BashEnabled lets the Job's bash nodes run a shell command on this host.
	// Off by default; a caller that sets it declares CapabilityBashNode on its
	// claim.
	BashEnabled bool
	// Browsers runs the Job's browser nodes in Chromium on this host. Nil by
	// default; a caller that sets it declares CapabilityBrowserNode,
	// CapabilityBrowserPageSettings, CapabilityBrowserVideo,
	// CapabilityBrowserPageErrors and CapabilityBrowserSession on its claim.
	Browsers *node.BrowserHost
	// Unrecorded runs the Job of a run that was launched with record false. The
	// control plane gets heartbeats and, however the run ends, one discard. It gets
	// no progress events, no result and no video.
	Unrecorded bool
	// Videos is where the videos of an unrecorded Job go. Nil records none.
	Videos node.BrowserVideos
	// Downloads is where the files that the pages of an unrecorded Job download go. Nil drops
	// their content.
	Downloads node.BrowserDownloads
}

type Client struct {
	config Config
}

type Result struct {
	Status       string
	Execution    *spi.FlowExecutionResult
	ErrorMessage *string
	// DiscardError tells why the discard of an unrecorded Job failed. The control
	// plane then deletes the run when its lease is over. It says nothing about the
	// flow.
	DiscardError error
}

const (
	defaultTimeout   = 45 * time.Second
	defaultHeartbeat = 10 * time.Second
)

func NewClient(cfg Config) (*Client, error) {
	if cfg.BaseURL == "" || cfg.JobToken == "" || cfg.RunnerID == "" ||
		cfg.BootID == uuid.Nil {
		return nil, errors.New("one-shot Job runner requires a URL, token, and runner identity")
	}
	if (cfg.Videos != nil || cfg.Downloads != nil) && !cfg.Unrecorded {
		return nil, errors.New("only an unrecorded Job has a place of its own for videos and downloads")
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	if cfg.Heartbeat <= 0 {
		cfg.Heartbeat = defaultHeartbeat
	}
	return &Client{config: cfg}, nil
}

func (c *Client) Run(ctx context.Context, job Job) (Result, error) {
	if job.JobID == uuid.Nil {
		return Result{}, errors.New("one-shot Job runner requires a Job ID")
	}
	cfg := c.config
	runtimeConfig := config.Config{
		BaseURL:           cfg.BaseURL,
		RunnerID:          cfg.RunnerID,
		MaxParallelFlows:  1,
		RequestTimeout:    cfg.Timeout,
		HeartbeatInterval: cfg.Heartbeat,

		MaxBufferedResponseBytes: config.DefaultMaxBufferedResponseBytes,
		BashEnabled:              cfg.BashEnabled,
	}
	claimed := &controlplane.ClaimedJob{
		JobID:           job.JobID,
		ExecutionID:     job.ExecutionID,
		FlowID:          job.FlowID,
		LeaseExpiresAt:  job.LeaseExpiresAt,
		FlowDefinition:  job.FlowDefinition,
		Inputs:          job.Inputs,
		SecretInputKeys: job.SecretInputKeys,
		ReplacedSecrets: job.replacedSecrets,
		ReferencedFlows: job.ReferencedFlows,

		MaxHTTPCallsPerExecution: job.MaxHTTPCallsPerExecution,
		TraceContext:             job.TraceContext.Sanitized(),
	}
	var outcome runtime.Outcome
	var err error
	if cfg.Unrecorded {
		outcome, err = runtime.RunUnrecorded(
			ctx, runtimeConfig, cfg.JobToken, cfg.BootID, claimed, cfg.Browsers,
			runtime.BrowserFiles{Videos: cfg.Videos, Downloads: cfg.Downloads},
		)
	} else {
		outcome, err = runtime.RunOne(ctx, runtimeConfig, cfg.JobToken, cfg.BootID, claimed, cfg.Browsers)
	}
	return Result{
		Status: outcome.Status, Execution: outcome.Result, ErrorMessage: outcome.ErrorMessage,
		DiscardError: outcome.DiscardError,
	}, err
}

// Discard ends an unrecorded Job that the caller claimed and does not run.
func (c *Client) Discard(ctx context.Context, job Job) error {
	client := controlplane.NewJobClient(c.config.BaseURL, c.config.JobToken, c.config.Timeout)
	return client.Discard(spi.WithTraceContext(ctx, job.TraceContext.Sanitized()), job.JobID)
}
