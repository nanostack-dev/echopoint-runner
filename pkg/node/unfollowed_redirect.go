package node

import (
	"context"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// UnfollowedRedirectReporter is the optional interface a node RESULT implements
// when its server can answer with a redirect. UnfollowedRedirect returns the host
// that the redirect leads to when follow_redirects: true would follow it and the
// step does not set the field. Runners before that field followed it outside
// Cloud, so the author may not expect the 3xx.
type UnfollowedRedirectReporter interface {
	UnfollowedRedirect() string
}

// UnfollowedRedirectHint is what an error of node nodeID adds about a redirect to
// host that it did not follow, or "" without a host. The host stays out when the
// node reports a secret that masking by value would miss.
func UnfollowedRedirectHint(ctx context.Context, nodeID, host string) string {
	if host == "" {
		return ""
	}
	to := " to " + host
	if redact.Sealed(ctx, nodeID) {
		to = ""
	}
	return ". The server redirected" + to +
		" and the step did not follow: set follow_redirects: true to follow redirects"
}

func followsRedirects(setting *bool) bool { return setting != nil && *setting }
