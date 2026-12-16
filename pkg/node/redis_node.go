package node

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/redis/go-redis/v9"
	"github.com/rs/zerolog/log"

	"github.com/nanostack-dev/echopoint-runner/pkg/extractors"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	defaultRedisTimeoutMs = 5000
	databaseOutputReply   = "reply"
)

// redisCommandPattern is one command token: a name, or a name with dots, bars
// and dashes. A space would make it several tokens.
var redisCommandPattern = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.|-]*$`)

// refusedRedisCommands are never sent: they change the server, run code on it,
// open a stream a step cannot read or move the connection out of its role.
//
//nolint:gochecknoglobals // immutable list of refused commands
var refusedRedisCommands = []string{
	"FLUSHALL", "FLUSHDB", "CONFIG", "SHUTDOWN", "DEBUG", "MODULE", "SCRIPT", "EVAL", "EVALSHA",
	"EVAL_RO", "EVALSHA_RO", "FUNCTION", "FCALL", "FCALL_RO", "ACL", "MONITOR", "SUBSCRIBE",
	"PSUBSCRIBE", "SSUBSCRIBE", "SYNC", "PSYNC", "REPLICAOF", "SLAVEOF", "MIGRATE", "CLUSTER",
	"FAILOVER", "SAVE", "BGSAVE", "BGREWRITEAOF",
}

// publishRedisCommands write to subscribers although COMMAND INFO does not
// flag them "write".
//
//nolint:gochecknoglobals // immutable list of commands that act as writes
var publishRedisCommands = []string{"PUBLISH", "SPUBLISH"}

// RedisData configures one command on a customer's Redis or Valkey.
type RedisData struct {
	// URL is the connection URL (redis:// or rediss://), a template that names
	// a secret flow input.
	URL string `json:"url"`
	// Command is one token. It is not a template.
	Command string `json:"command"`
	// Args are resolved from templates; each is sent as one bulk string.
	Args []any `json:"args"`
	// WritesAllowed lets a write command run.
	WritesAllowed bool `json:"writes_allowed"`
	TimeoutMs     int  `json:"timeout_ms"`
}

// RedisNode runs one command on a customer's private Redis or Valkey, on a
// self-hosted runner. It never retries a command it sent.
type RedisNode struct {
	BaseNode

	Data RedisData `json:"data"`
}

// AsRedisNode safely casts an AnyNode to a RedisNode.
func AsRedisNode(n AnyNode) (*RedisNode, bool) {
	typed, ok := n.(*RedisNode)
	return typed, ok
}

func (n *RedisNode) base() *BaseNode {
	return &n.BaseNode
}

func (n *RedisNode) GetData() RedisData {
	return n.Data
}

// Validate rejects a configuration the node could never run: a missing or
// malformed command, a refused command, a timeout out of bounds.
func (n *RedisNode) Validate() error {
	command := n.Data.Command
	switch {
	case strings.TrimSpace(n.Data.URL) == "":
		return fmt.Errorf("redis node %s: url is required", n.GetID())
	case command == "":
		return fmt.Errorf("redis node %s: command is required", n.GetID())
	case !redisCommandPattern.MatchString(command):
		return fmt.Errorf("redis node %s: command must be one token such as GET; pass the rest as args", n.GetID())
	case isRefusedRedisCommand(command):
		return spi.NewUserError(
			databaseCommandRefusedCode,
			fmt.Sprintf(
				"redis node %s: %s is refused: a database step never runs it",
				n.GetID(),
				strings.ToUpper(command),
			),
			nil,
		)
	}
	return validateDatabaseTimeout(fmt.Sprintf("redis node %s", n.GetID()), n.Data.TimeoutMs)
}

func isRefusedRedisCommand(command string) bool {
	name, _, _ := strings.Cut(strings.ToUpper(command), "|")
	return slices.Contains(refusedRedisCommands, name)
}

// InputSchema infers inputs from the template references in url and args.
func (n *RedisNode) InputSchema() []string {
	si := &SchemaInference{}
	vars := map[string]bool{}
	for _, ref := range si.ExtractTemplateVariables(n.Data.URL) {
		vars[ref] = true
	}
	for _, ref := range si.ExtractTemplateVariables(n.Data.Args) {
		vars[ref] = true
	}
	refs := make([]string, 0, len(vars))
	for ref := range vars {
		refs = append(refs, ref)
	}
	return refs
}

// OutputSchema lists reply and the outputs the node declares.
func (n *RedisNode) OutputSchema() []string {
	schema := []string{databaseOutputReply}
	for _, output := range n.GetOutputs() {
		schema = append(schema, output.Name)
	}
	return schema
}

// RedisExecutionResult stores redis node execution data.
type RedisExecutionResult struct {
	spi.BaseExecutionResult

	Command    string   `json:"command"`
	Args       []string `json:"args"`
	Reply      any      `json:"reply"`
	DurationMs int64    `json:"duration_ms"`

	// assertionCtx reads {"reply": ...}. It is never serialized.
	assertionCtx extractors.ResponseContext
}

// AssertionContext exposes {"reply": value} to the engine's assertion and output
// pass, as a response body. It is nil on a failure.
func (r *RedisExecutionResult) AssertionContext() extractors.ResponseContext {
	return r.assertionCtx
}

func (n *RedisNode) Execute(ctx spi.ExecutionContext) (spi.AnyResult, error) {
	startTime := time.Now()
	secrets := databaseURLSecrets(ctx, n.Data.URL)
	inputs := secrets.maskInputs(ctx.Inputs)
	if err := databaseCloudJobError(); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	if err := databaseNodeConfigError(n.Validate()); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	if err := missingDatabaseInputs(n.InputSchema(), ctx.Inputs); err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	resolvedURL, args, err := n.resolve(ctx)
	if err != nil {
		return n.errorResult(inputs, nil, err, startTime), err
	}
	secrets.learn(ctx.Context(), n.GetID(), resolvedURL)

	log.Debug().Str("nodeID", n.GetID()).Str("command", n.Data.Command).Msg("Starting redis node execution")
	timeout := databaseTimeout(n.Data.TimeoutMs, defaultRedisTimeoutMs)
	reply, runErr := n.run(ctx.Context(), resolvedURL, args, timeout, secrets)
	if runErr != nil {
		return n.errorResult(inputs, args, runErr, startTime), runErr
	}
	result := &RedisExecutionResult{
		NodeID:       n.GetID(),
		DisplayName:  n.GetDisplayName(),
		NodeType:     spi.KindRedis,
		Inputs:       inputs,
		Outputs:      map[string]any{databaseOutputReply: reply},
		ExecutedAt:   time.Now(),
		Command:      n.Data.Command,
		Args:         args,
		Reply:        reply,
		DurationMs:   time.Since(startTime).Milliseconds(),
		assertionCtx: extractors.NewValueResponseContext(map[string]any{databaseOutputReply: reply}),
	}
	log.Info().
		Str("nodeID", n.GetID()).
		Str("command", n.Data.Command).
		Int64("durationMs", result.DurationMs).
		Msg("Redis node command completed; deferring assertions/outputs to engine pass")
	return result, nil
}

// resolve resolves the url and the args, each arg to the text sent for it.
func (n *RedisNode) resolve(ctx spi.ExecutionContext) (string, []string, error) {
	resolvedURL, err := resolveDatabaseValue(ctx, n.Data.URL)
	if missing, ok := templateValueMissingIn(err); ok {
		return "", nil, missing
	}
	if err != nil {
		return "", nil, spi.NewUserError(databaseInputInvalidCode, "could not resolve the url template", nil)
	}
	text, isText := resolvedURL.(string)
	if !isText || !strings.HasPrefix(text, "redis://") && !strings.HasPrefix(text, "rediss://") {
		return "", nil, spi.NewUserError(
			databaseInputInvalidCode, "the database url must start with redis:// or rediss://", nil,
		)
	}
	args := make([]string, 0, len(n.Data.Args))
	for index, arg := range n.Data.Args {
		resolved, resolveErr := resolveDatabaseValue(ctx, arg)
		if missing, ok := templateValueMissingIn(resolveErr); ok {
			return "", nil, missing
		}
		if resolveErr != nil {
			return "", nil, spi.NewUserError(
				databaseInputInvalidCode, fmt.Sprintf("could not resolve args[%d]", index), nil,
			)
		}
		args = append(args, FormatTemplateValue(resolved))
	}
	return text, args, nil
}

// run opens one client, pings, checks the command against writes_allowed, sends
// the command once and closes the client. The timeout bounds all of it.
func (n *RedisNode) run(
	parent context.Context, rawURL string, args []string, timeout time.Duration, secrets databaseSecrets,
) (any, *spi.UserError) {
	options, err := redis.ParseURL(rawURL)
	if err != nil {
		return nil, databaseError(databaseInputInvalidCode, "the database url is not valid", secrets)
	}
	options.MaxRetries = -1
	options.Protocol = 2
	options.DialTimeout = timeout
	options.ReadTimeout = timeout
	options.WriteTimeout = timeout
	options.PoolSize = 1
	options.Dialer = databaseDialer(timeout)
	options.DisableIdentity = true
	client := redis.NewClient(options)
	defer func() { _ = client.Close() }()

	stepCtx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	if pingErr := client.Ping(stepCtx).Err(); pingErr != nil {
		return nil, databaseError(
			databaseUnreachableCode, "could not connect to the database: "+pingErr.Error(), secrets,
		)
	}
	if !n.Data.WritesAllowed {
		if refusal := n.refuseWrite(stepCtx, client, args, secrets); refusal != nil {
			return nil, refusal
		}
	}
	command := make([]any, 0, len(args)+1)
	command = append(command, n.Data.Command)
	for _, arg := range args {
		command = append(command, arg)
	}
	reply, doErr := client.Do(stepCtx, command...).Result()
	if doErr != nil {
		if errors.Is(doErr, redis.Nil) {
			return nil, nil
		}
		return nil, classifyRedisError(doErr, stepCtx.Err() != nil, secrets)
	}
	return redisReply(reply), nil
}

// classifyRedisError classifies a failure after the command was sent. The
// deadline comes first; a server error reply says the command did not run.
func classifyRedisError(err error, timedOut bool, secrets databaseSecrets) *spi.UserError {
	if timedOut {
		return databaseError(
			databaseOutcomeUnknownCode,
			"the command did not finish before the timeout; it may or may not have run", secrets,
		)
	}
	if replyErr, ok := errors.AsType[redis.Error](err); ok {
		return databaseError(databaseCommandFailedCode, replyErr.Error(), secrets)
	}
	return databaseError(
		databaseOutcomeUnknownCode,
		"the connection was lost after the command was sent; it may or may not have run", secrets,
	)
}

// refuseWrite asks the server whether the command writes. It refuses a command
// flagged "write", a command the server does not know, and PUBLISH, which
// COMMAND INFO does not flag. A command with subcommands (XGROUP CREATE) is
// judged by its first arg.
func (n *RedisNode) refuseWrite(
	ctx context.Context, client *redis.Client, args []string, secrets databaseSecrets,
) *spi.UserError {
	refused := func(reason string) *spi.UserError {
		return databaseError(
			databaseWritesNotAllowedCode,
			"this database step is read-only: "+reason+" (enable writes on the connection to allow it)",
			secrets,
		)
	}
	name, _, _ := strings.Cut(strings.ToUpper(n.Data.Command), "|")
	if slices.Contains(publishRedisCommands, name) {
		return refused(name + " writes to subscribers")
	}
	info, err := redisCommandInfo(ctx, client, n.Data.Command)
	if err != nil {
		return classifyRedisInfoError(err, ctx.Err() != nil, secrets)
	}
	if info == nil {
		return refused("the server does not know the command " + strings.ToUpper(n.Data.Command))
	}
	if info.hasSubcommands && !strings.Contains(n.Data.Command, "|") {
		if len(args) == 0 {
			return refused(strings.ToUpper(n.Data.Command) + " needs a subcommand the step cannot check")
		}
		info, err = redisCommandInfo(ctx, client, n.Data.Command+"|"+args[0])
		if err != nil {
			return classifyRedisInfoError(err, ctx.Err() != nil, secrets)
		}
		if info == nil {
			return refused("the server does not know the subcommand " + strings.ToUpper(n.Data.Command+" "+args[0]))
		}
	}
	if info.writes {
		return refused(strings.ToUpper(n.Data.Command) + " writes")
	}
	return nil
}

// classifyRedisInfoError reports a failure of the COMMAND INFO lookup, which
// writes nothing: the step fails as unreachable, not as an unknown outcome.
func classifyRedisInfoError(err error, timedOut bool, secrets databaseSecrets) *spi.UserError {
	if timedOut {
		return databaseError(databaseUnreachableCode, "could not check the command before the timeout", secrets)
	}
	return databaseError(databaseUnreachableCode, "could not check the command: "+err.Error(), secrets)
}

// redisCommandFacts is what COMMAND INFO says about one command.
type redisCommandFacts struct {
	writes         bool
	hasSubcommands bool
}

const redisSubcommandsIndex = 9

// redisCommandInfo runs COMMAND INFO. It returns nil for a command the server
// does not know.
func redisCommandInfo(ctx context.Context, client *redis.Client, command string) (*redisCommandFacts, error) {
	reply, err := client.Do(ctx, "COMMAND", "INFO", command).Result()
	if err != nil {
		return nil, err
	}
	entries, ok := reply.([]any)
	if !ok || len(entries) == 0 || entries[0] == nil {
		return nil, nil //nolint:nilnil // nil facts mean an unknown command
	}
	fields, ok := entries[0].([]any)
	if !ok {
		return nil, nil //nolint:nilnil // an entry in another shape is treated as unknown
	}
	facts := &redisCommandFacts{}
	const flagsIndex = 2
	if len(fields) > flagsIndex {
		if flags, isList := fields[flagsIndex].([]any); isList {
			for _, flag := range flags {
				if strings.EqualFold(fmt.Sprint(flag), "write") {
					facts.writes = true
				}
			}
		}
	}
	if len(fields) > redisSubcommandsIndex {
		if subcommands, isList := fields[redisSubcommandsIndex].([]any); isList && len(subcommands) > 0 {
			facts.hasSubcommands = true
		}
	}
	return facts, nil
}

// redisReply converts a reply to JSON-friendly values: text, integers, floats,
// booleans, nil, arrays and maps, recursively.
func redisReply(reply any) any {
	switch typed := reply.(type) {
	case nil, bool, int64, float64:
		return typed
	case string:
		return strings.ToValidUTF8(typed, string(utf8.RuneError))
	case int:
		return int64(typed)
	case []any:
		items := make([]any, len(typed))
		for i, item := range typed {
			items[i] = redisReply(item)
		}
		return items
	case map[any]any:
		fields := make(map[string]any, len(typed))
		for key, item := range typed {
			fields[fmt.Sprint(key)] = redisReply(item)
		}
		return fields
	case map[string]any:
		fields := make(map[string]any, len(typed))
		for key, item := range typed {
			fields[key] = redisReply(item)
		}
		return fields
	case error:
		return typed.Error()
	default:
		return fmt.Sprint(typed)
	}
}

func (n *RedisNode) errorResult(inputs map[string]any, args []string, err error, startedAt time.Time) spi.AnyResult {
	return &RedisExecutionResult{
		BaseExecutionResult: failedNodeBase(n.BaseNode, inputs, err, failureDetails{
			Kind: spi.KindRedis, Code: spi.ErrorCode(err), Message: spi.SafeErrorMessage(err),
		}),
		Command:    n.Data.Command,
		Args:       args,
		DurationMs: time.Since(startedAt).Milliseconds(),
	}
}
