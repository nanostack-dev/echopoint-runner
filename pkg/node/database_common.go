package node

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// Error codes of the database nodes. A statement or command that was sent is
// never retried: an outcome the runner cannot know fails the step.
const (
	databaseUnreachableCode      = "DATABASE_UNREACHABLE"
	databaseWritesNotAllowedCode = "DATABASE_WRITES_NOT_ALLOWED"
	databaseStatementFailedCode  = "DATABASE_STATEMENT_FAILED"
	databaseCommandFailedCode    = "DATABASE_COMMAND_FAILED"
	databaseCommandRefusedCode   = "DATABASE_COMMAND_REFUSED"
	databaseOutcomeUnknownCode   = "DATABASE_OUTCOME_UNKNOWN"
	databaseNeedsSelfHostedCode  = "DATABASE_NEEDS_SELF_HOSTED_RUNNER"
	databaseInputInvalidCode     = "DATABASE_INPUT_INVALID"

	// maxDatabaseTimeoutMs bounds the whole step: connect and statement.
	maxDatabaseTimeoutMs = 60000
)

// databaseSecrets holds the text that must not reach a result, an error or a
// log: the resolved connection URL, its password in every form it can be
// written in, and the user:password pair.
type databaseSecrets struct {
	values []string
}

// newDatabaseSecrets collects the secret text of a connection URL. It reads the
// URL by hand as well as with net/url: a URL net/url refuses (a bad port) is
// the one whose error text repeats it whole.
func newDatabaseSecrets(rawURL string) databaseSecrets {
	var values []string
	add := func(text string) {
		if text != "" && !slices.Contains(values, text) {
			values = append(values, text)
		}
	}
	add(rawURL)
	rest := rawURL
	if _, afterScheme, found := strings.Cut(rawURL, "://"); found {
		rest = afterScheme
	}
	authority := rest
	if cut := strings.IndexAny(rest, "/?#"); cut >= 0 {
		authority = rest[:cut]
	}
	_, query, _ := strings.Cut(rest, "?")
	query, _, _ = strings.Cut(query, "#")
	if at := strings.LastIndex(authority, "@"); at >= 0 {
		userinfo := authority[:at]
		add(userinfo)
		if user, password, hasPassword := strings.Cut(userinfo, ":"); hasPassword {
			addForms(add, password)
			addForms(add, user+":"+password)
		}
	}
	for pair := range strings.SplitSeq(query, "&") {
		if key, value, found := strings.Cut(pair, "="); found && (key == "password" || key == "sslpassword") {
			addForms(add, value)
		}
	}
	return databaseSecrets{values: values}
}

// addForms adds text as written and as percent-decoded.
func addForms(add func(string), text string) {
	add(text)
	if decoded, err := url.PathUnescape(text); err == nil {
		add(decoded)
	}
	if decoded, err := url.QueryUnescape(text); err == nil {
		add(decoded)
	}
}

// password returns the password of the URL, decoded, or "".
func (s databaseSecrets) password(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.User == nil {
		return ""
	}
	password, _ := parsed.User.Password()
	return password
}

// sanitize replaces every secret in text with the mask, longest first.
func (s databaseSecrets) sanitize(text string) string {
	ordered := slices.Clone(s.values)
	slices.SortFunc(ordered, func(a, b string) int { return len(b) - len(a) })
	for _, secret := range ordered {
		text = strings.ReplaceAll(text, secret, redact.Mask)
	}
	return text
}

// learn adds the URL and its password to the run's redaction, so a copy that
// reaches a result by another path is masked too. A password shorter than
// redact.MinLearnedLength is left out: learning it would withhold the node's
// report, and the sanitizer already covers every text this node writes.
func (s databaseSecrets) learn(ctx context.Context, nodeID, rawURL string) {
	redact.LearnOutput(ctx, nodeID, "url", rawURL)
	if password := s.password(rawURL); len([]rune(password)) >= redact.MinLearnedLength {
		redact.LearnOutput(ctx, nodeID, "password", password)
	}
}

// maskInputs copies inputs with every secret removed from its text values: the
// result reports the inputs, and the connection URL is one of them.
func (s databaseSecrets) maskInputs(inputs map[string]any) map[string]any {
	if inputs == nil {
		return nil
	}
	masked := make(map[string]any, len(inputs))
	for key, value := range inputs {
		if text, isText := value.(string); isText {
			masked[key] = s.sanitize(text)
			continue
		}
		masked[key] = value
	}
	return masked
}

// databaseError builds a UserError whose text is sanitized. The cause is left
// out: a driver error carries the URL, and UserError.Error repeats its cause.
func databaseError(code, message string, secrets databaseSecrets) *spi.UserError {
	return spi.NewUserError(code, secrets.sanitize(message), nil)
}

// databaseCloudJobError is the failure of a database step on a Cloud job.
func databaseCloudJobError() error {
	if !clouddial.Job() {
		return nil
	}
	return spi.NewUserError(
		databaseNeedsSelfHostedCode,
		"a database step runs only on a self-hosted runner or the CLI",
		nil,
	)
}

// databaseTimeout returns the step timeout, applying the default.
func databaseTimeout(timeoutMs, defaultMs int) time.Duration {
	if timeoutMs <= 0 {
		timeoutMs = defaultMs
	}
	return time.Duration(timeoutMs) * time.Millisecond
}

// validateDatabaseTimeout rejects a timeout outside 0 (default) to the maximum.
func validateDatabaseTimeout(kind string, timeoutMs int) error {
	if timeoutMs < 0 || timeoutMs > maxDatabaseTimeoutMs {
		return fmt.Errorf("%s: timeout_ms (%d) must be between 1 and %d", kind, timeoutMs, maxDatabaseTimeoutMs)
	}
	return nil
}

// resolveDatabaseValue resolves the templates of a url or an argument with the
// semantics of the request node.
func resolveDatabaseValue(ctx spi.ExecutionContext, value any) (any, error) {
	return NewTemplateResolverWithDynamics(ctx.Inputs, ctx.DynamicVars).Resolve(value)
}

// missingDatabaseInputs reports the first template reference with no value,
// as the request node does.
func missingDatabaseInputs(schema []string, inputs map[string]any) error {
	for _, dep := range schema {
		if _, exists := inputs[dep]; !exists {
			return spi.NewUserError(
				"NODE_INPUT_VALIDATION_FAILED", fmt.Sprintf("missing required input: %s", dep), nil,
			)
		}
	}
	return nil
}

// databaseNodeConfigError reports a node configuration a node built outside the
// registry never validated, as a user error with a code.
func databaseNodeConfigError(err error) error {
	if err == nil {
		return nil
	}
	if _, isUser := spi.AsUserError(err); isUser {
		return err
	}
	return spi.NewUserError(databaseInputInvalidCode, err.Error(), nil)
}

// databaseURLSecrets resolves the url template as far as it resolves, to learn
// the secrets of the connection before any failure can report them. A url that
// does not resolve to a URL has none.
func databaseURLSecrets(ctx spi.ExecutionContext, urlTemplate string) databaseSecrets {
	resolved, err := resolveDatabaseValue(ctx, urlTemplate)
	if text, isText := resolved.(string); err == nil && isText && strings.Contains(text, "://") {
		return newDatabaseSecrets(text)
	}
	return databaseSecrets{}
}

// databaseDialFunc opens the network connection of a database step.
type databaseDialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// databaseDialer is the one seam every network dial of the postgres and redis
// nodes goes through: both hand it to their driver, and neither resolves a host
// or dials by itself. It dials through the runner's private network dialer
// when one is installed (netdial.Set), else through a plain net.Dialer; the
// step timeout bounds both.
func databaseDialer(timeout time.Duration) databaseDialFunc {
	if dial := netdial.Get(); dial != nil {
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			dialCtx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			return dial(dialCtx, network, addr)
		}
	}
	dialer := &net.Dialer{Timeout: timeout}
	return dialer.DialContext
}
