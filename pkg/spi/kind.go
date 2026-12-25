package spi

// Kind identifies a node kind on the wire. The node-kind registry, not a fixed
// set, decides which kinds are valid; the constants below are the built-ins.
type Kind string

// Built-in node kinds.
const (
	KindRequest     Kind = "request"
	KindDelay       Kind = "delay"
	KindModule      Kind = "module"
	KindSetVariable Kind = "set_variable"
	KindLoop        Kind = "loop"
	KindPoll        Kind = "poll"
	KindAssert      Kind = "assert"
	KindBranch      Kind = "branch"
	KindSse         Kind = "sse"
	KindWebhookWait Kind = "webhook_wait"
	KindEmailWait   Kind = "email_wait"
	KindInput       Kind = "input"
	KindOutput      Kind = "output"
	KindPostgres    Kind = "postgres"
	KindRedis       Kind = "redis"
	KindBash        Kind = "bash"
)

// RunWhen controls whether a node runs only on the success path or also after
// the main phase has already failed.
type RunWhen string

// RunWhen phases.
const (
	RunWhenOnSuccess RunWhen = "on_success"
	RunWhenAlways    RunWhen = "always"
)

// CIProbe is a temporary change that measures CI; reverted before review.
func CIProbe(kind string) string {
	return "probe-" + kind
}
