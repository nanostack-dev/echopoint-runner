package node

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Error codes of the bash node. A command that started is never retried.
const (
	// BashNotEnabledCode fails a bash node on a runner whose operator did not
	// enable it (runner.WithBashEnabled, ECHOPOINT_BASH_ENABLED).
	BashNotEnabledCode       = "BASH_NOT_ENABLED"
	bashExitNonzeroCode      = "BASH_EXIT_NONZERO"
	bashTimeoutCode          = "BASH_TIMEOUT"
	bashStartFailedCode      = "BASH_START_FAILED"
	bashNeedsSelfHostedCode  = "BASH_NEEDS_SELF_HOSTED_RUNNER"
	bashInputInvalidCode     = "BASH_INPUT_INVALID"
	bashCancelledCode        = "BASH_CANCELLED"
	bashNodeInputMissingCode = "NODE_INPUT_VALIDATION_FAILED"
)

// Limits of the bash node.
const (
	defaultBashTimeoutMs = 60000
	maxBashTimeoutMs     = 600000
	maxBashCommandBytes  = 64 << 10
	maxBashEnvEntries    = 32
	// maxBashStreamBytes is how much of stdout and of stderr a result keeps.
	maxBashStreamBytes = 64 << 10
	// bashStreamMaskMargin is how much more than maxBashStreamBytes a stream
	// keeps before masking: a secret that straddles the cut is masked whole.
	bashStreamMaskMargin = 4 << 10
)

// Output names of the bash node.
const (
	bashOutputExitCode        = "exit_code"
	bashOutputStdout          = "stdout"
	bashOutputStderr          = "stderr"
	bashOutputStdoutTruncated = "stdout_truncated"
	bashOutputStderrTruncated = "stderr_truncated"
	bashOutputDurationMs      = "duration_ms"
)

var bashEnvKeyPattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)

// bashReservedEnv are the variables the runner sets itself (PATH, HOME, LANG)
// and those that change how bash starts or what the loader injects. A step
// output resolved into one of them would run code the command never named.
//
//nolint:gochecknoglobals // immutable lookup table
var bashReservedEnv = []string{"PATH", "HOME", "LANG", "BASH_ENV", "ENV", "SHELLOPTS", "BASHOPTS", "IFS", "PS4"}

// bashReservedEnvPrefixes are the dynamic loader's variables.
//
//nolint:gochecknoglobals // immutable lookup table
var bashReservedEnvPrefixes = []string{"LD_", "DYLD_"}

type bashEnabledKey struct{}

// WithBashEnabled returns ctx telling the bash nodes run on it whether the
// runner's operator enabled them. Without it they fail with BashNotEnabledCode.
func WithBashEnabled(ctx context.Context, enabled bool) context.Context {
	if !enabled {
		return ctx
	}
	return context.WithValue(ctx, bashEnabledKey{}, true)
}

func bashEnabled(ctx context.Context) bool {
	enabled, _ := ctx.Value(bashEnabledKey{}).(bool)
	return enabled
}

// BashData configures one shell command on the runner's host.
type BashData struct {
	// Command runs as `bash -c`. It is not a template: values reach it only as
	// environment variables, so a step output cannot inject shell syntax.
	Command string `json:"command"`
	// Env adds environment variables. Values are templates, resolved like any
	// other node field.
	Env       map[string]string `json:"env,omitempty"`
	TimeoutMs int               `json:"timeout_ms,omitempty"`
}

// BashNode runs one shell command on a self-hosted runner whose operator
// enabled it. It never retries a command it started.
type BashNode struct {
	BaseNode

	Data BashData `json:"data"`
}

// AsBashNode safely casts an AnyNode to a BashNode.
func AsBashNode(n AnyNode) (*BashNode, bool) {
	typed, ok := n.(*BashNode)
	return typed, ok
}

func (n *BashNode) base() *BaseNode {
	return &n.BaseNode
}

func (n *BashNode) GetData() BashData {
	return n.Data
}

// Validate rejects a configuration the node could never run.
func (n *BashNode) Validate() error {
	prefix := fmt.Sprintf("bash node %s", n.GetID())
	switch {
	case strings.TrimSpace(n.Data.Command) == "":
		return fmt.Errorf("%s: command is required", prefix)
	case len(n.Data.Command) > maxBashCommandBytes:
		return fmt.Errorf("%s: command is %d bytes, at most %d", prefix, len(n.Data.Command), maxBashCommandBytes)
	case strings.Contains(n.Data.Command, "{{"):
		return fmt.Errorf(
			"%s: command must not contain {{ }} templates; pass values in env and read them as $NAME", prefix,
		)
	case len(n.Data.Env) > maxBashEnvEntries:
		return fmt.Errorf("%s: env has %d entries, at most %d", prefix, len(n.Data.Env), maxBashEnvEntries)
	case n.Data.TimeoutMs < 0 || n.Data.TimeoutMs > maxBashTimeoutMs:
		return fmt.Errorf("%s: timeout_ms (%d) must be between 1 and %d", prefix, n.Data.TimeoutMs, maxBashTimeoutMs)
	}
	for _, key := range slices.Sorted(maps.Keys(n.Data.Env)) {
		if err := validateBashEnvKey(key); err != nil {
			return fmt.Errorf("%s: %w", prefix, err)
		}
	}
	return nil
}

func validateBashEnvKey(key string) error {
	if !bashEnvKeyPattern.MatchString(key) {
		return fmt.Errorf("env key %q must match ^[A-Z_][A-Z0-9_]*$", key)
	}
	if slices.Contains(bashReservedEnv, key) {
		return fmt.Errorf("env key %q is reserved: the runner sets PATH, HOME and LANG, and refuses "+
			"variables that change how bash starts", key)
	}
	for _, reserved := range bashReservedEnvPrefixes {
		if strings.HasPrefix(key, reserved) {
			return fmt.Errorf("env key %q is reserved: the runner refuses dynamic loader variables", key)
		}
	}
	return nil
}

// InputSchema infers inputs from the template references in the env values.
func (n *BashNode) InputSchema() []string {
	si := &SchemaInference{}
	vars := map[string]bool{}
	for _, value := range n.Data.Env {
		for _, ref := range si.ExtractTemplateVariables(value) {
			vars[ref] = true
		}
	}
	return slices.Sorted(maps.Keys(vars))
}

// OutputSchema lists the command's outputs, and the outputs the node declares.
func (n *BashNode) OutputSchema() []string {
	schema := []string{
		bashOutputExitCode, bashOutputStdout, bashOutputStderr,
		bashOutputStdoutTruncated, bashOutputStderrTruncated, bashOutputDurationMs,
	}
	for _, output := range n.GetOutputs() {
		schema = append(schema, output.Name)
	}
	return schema
}

// BashExecutionResult stores bash node execution data.
type BashExecutionResult struct {
	spi.BaseExecutionResult

	Command         string `json:"command"`
	ExitCode        int    `json:"exit_code"`
	Stdout          string `json:"stdout"`
	Stderr          string `json:"stderr"`
	StdoutTruncated bool   `json:"stdout_truncated"`
	StderrTruncated bool   `json:"stderr_truncated"`
	DurationMs      int64  `json:"duration_ms"`

	// assertionCtx reads the command's outcome as a body. It is never
	// serialized.
	assertionCtx extractors.ResponseContext
}

// AssertionContext exposes the outputs to the engine's assertion and output
// pass, as a response body. It is nil on a failure.
func (r *BashExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

// bashOutcome is what a command that ran reported.
type bashOutcome struct {
	exitCode        int
	stdout          string
	stderr          string
	stdoutTruncated bool
	stderrTruncated bool
	duration        time.Duration
	timedOut        bool
	cancelled       bool
}

func (o bashOutcome) outputs() map[string]any {
	return map[string]any{
		bashOutputExitCode:        o.exitCode,
		bashOutputStdout:          o.stdout,
		bashOutputStderr:          o.stderr,
		bashOutputStdoutTruncated: o.stdoutTruncated,
		bashOutputStderrTruncated: o.stderrTruncated,
		bashOutputDurationMs:      o.duration.Milliseconds(),
	}
}

// bashRun is one command to run.
type bashRun struct {
	command string
	env     []string
	timeout time.Duration
}

func (n *BashNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startTime := time.Now()
	if err := bashCloudJobError(); err != nil {
		return n.errorResult(ctx.Inputs, nil, err, startTime), err
	}
	if !bashEnabled(ctx.Context()) {
		err := spi.NewUserError(BashNotEnabledCode,
			"this runner does not run bash steps; its operator enables them with ECHOPOINT_BASH_ENABLED=true", nil)
		return n.errorResult(ctx.Inputs, nil, err, startTime), err
	}
	if err := n.Validate(); err != nil {
		userErr := spi.NewUserError(bashInputInvalidCode, err.Error(), nil)
		return n.errorResult(ctx.Inputs, nil, userErr, startTime), userErr
	}
	for _, dep := range n.InputSchema() {
		if _, exists := ctx.Inputs[dep]; !exists {
			err := spi.NewUserError(bashNodeInputMissingCode, "missing required input: "+dep, nil)
			return n.errorResult(ctx.Inputs, nil, err, startTime), err
		}
	}
	env, err := n.resolveEnv(ctx)
	if err != nil {
		return n.errorResult(ctx.Inputs, nil, err, startTime), err
	}

	log.Debug().Str("nodeID", n.GetID()).Msg("Starting bash node execution")
	timeoutMs := n.Data.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = defaultBashTimeoutMs
	}
	outcome, runErr := runBash(ctx.Context(), bashRun{
		command: n.Data.Command,
		env:     env,
		timeout: time.Duration(timeoutMs) * time.Millisecond,
	})
	if runErr != nil {
		return n.errorResult(ctx.Inputs, nil, runErr, startTime), runErr
	}
	outcome.stdout, outcome.stdoutTruncated = bashStream(ctx.Context(), outcome.stdout, outcome.stdoutTruncated)
	outcome.stderr, outcome.stderrTruncated = bashStream(ctx.Context(), outcome.stderr, outcome.stderrTruncated)

	if failure := outcome.failure(timeoutMs); failure != nil {
		return n.errorResult(ctx.Inputs, &outcome, failure, startTime), failure
	}
	result := n.result(ctx.Inputs, outcome)
	result.assertionCtx = extractors.NewValueResponseContext(outcome.outputs())
	log.Info().
		Str("nodeID", n.GetID()).
		Int64("durationMs", result.DurationMs).
		Msg("Bash node command completed; deferring assertions/outputs to engine pass")
	return result, nil
}

// failure is the error of a command that ran but did not succeed.
func (o bashOutcome) failure(timeoutMs int) *spi.UserError {
	switch {
	case o.timedOut:
		return spi.NewUserError(bashTimeoutCode,
			fmt.Sprintf("command did not finish within %d ms; its process group was killed", timeoutMs), nil)
	case o.cancelled:
		return spi.NewUserError(bashCancelledCode, "the run was cancelled; the command's process group was killed", nil)
	case o.exitCode != 0:
		return spi.NewUserError(bashExitNonzeroCode, fmt.Sprintf("command exited with status %d", o.exitCode), nil)
	}
	return nil
}

// resolveEnv builds the command's whole environment: PATH, HOME and LANG are
// set by runBash; this adds the node's env with its templates resolved. A value
// that resolves to a non-string is passed as its JSON text.
func (n *BashNode) resolveEnv(ctx spi.ExecutionContext) ([]string, error) {
	resolver := NewTemplateResolverWithDynamics(ctx.Inputs, ctx.DynamicVars)
	env := make([]string, 0, len(n.Data.Env))
	for _, key := range slices.Sorted(maps.Keys(n.Data.Env)) {
		resolved, err := resolver.Resolve(n.Data.Env[key])
		if missing, ok := templateValueMissingIn(err); ok {
			return nil, missing
		}
		if err != nil {
			return nil, spi.NewUserError(bashInputInvalidCode, fmt.Sprintf("could not resolve env %s", key), nil)
		}
		text, isText := resolved.(string)
		if !isText {
			encoded, marshalErr := json.Marshal(resolved)
			if marshalErr != nil {
				return nil, spi.NewUserError(bashInputInvalidCode,
					fmt.Sprintf("env %s does not resolve to text", key), nil)
			}
			text = string(encoded)
		}
		if strings.ContainsRune(text, 0) {
			return nil, spi.NewUserError(bashInputInvalidCode,
				fmt.Sprintf("env %s contains a NUL byte", key), nil)
		}
		env = append(env, key+"="+text)
	}
	return env, nil
}

// bashStream keeps the first maxBashStreamBytes of a captured stream, as the
// command printed it: reports are masked at the run boundary. A secret that
// straddles the cut would leave its first part readable there, so the cut
// moves back to where the secret starts; the capture holds a margin past the
// cut to find one.
func bashStream(ctx context.Context, captured string, overflowed bool) (string, bool) {
	if len(captured) <= maxBashStreamBytes {
		return captured, overflowed
	}
	return captured[:redact.SafeCut(ctx, captured, maxBashStreamBytes)], true
}

// bashCloudJobError is the failure of a bash step on a Cloud job.
func bashCloudJobError() error {
	if !clouddial.Job() {
		return nil
	}
	return spi.NewUserError(bashNeedsSelfHostedCode, "a bash step runs only on a self-hosted runner", nil)
}

func (n *BashNode) result(inputs map[string]any, outcome bashOutcome) *BashExecutionResult {
	return &BashExecutionResult{
		NodeID:          n.GetID(),
		DisplayName:     n.GetDisplayName(),
		NodeType:        spi.KindBash,
		Inputs:          inputs,
		Outputs:         outcome.outputs(),
		ExecutedAt:      time.Now(),
		Command:         n.Data.Command,
		ExitCode:        outcome.exitCode,
		Stdout:          outcome.stdout,
		Stderr:          outcome.stderr,
		StdoutTruncated: outcome.stdoutTruncated,
		StderrTruncated: outcome.stderrTruncated,
		DurationMs:      outcome.duration.Milliseconds(),
	}
}

// errorResult reports a failed step. A command that ran keeps its outputs, so
// an always-run node can still read what it printed.
func (n *BashNode) errorResult(
	inputs map[string]any, outcome *bashOutcome, err error, startedAt time.Time,
) spi.AnyResult {
	if outcome != nil {
		result := n.result(inputs, *outcome)
		result.Fail(err, spi.ErrorCode(err))
		return result
	}
	return &BashExecutionResult{
		BaseExecutionResult: failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindBash, Code: spi.ErrorCode(err), Message: spi.SafeErrorMessage(err),
		}),
		Command:    n.Data.Command,
		ExitCode:   -1,
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
}
