package node

import (
	"context"
	"net/http"

	"github.com/nanostack-dev/echopoint-runner/internal/redirect"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// UnfollowedRedirect is a redirect that the author of a step may not expect as
// its result. The zero value is none.
type UnfollowedRedirect struct {
	// host is the host that the redirect leads to.
	host string
	// reason ends the sentence that says why the step did not follow it.
	reason string
}

// UnfollowedRedirectReporter is the optional interface a node RESULT implements
// when its server can answer with a redirect.
type UnfollowedRedirectReporter interface {
	UnfollowedRedirect() UnfollowedRedirect
}

// unfollowedRedirect returns the redirect of answer when it needs an explanation:
//   - the step does not set follow_redirects, and true would follow it. Runners
//     before that field followed it outside Cloud;
//   - the step sets true, and the redirect would take its body to another origin.
func unfollowedRedirect(followRedirects *bool, answer *http.Response) UnfollowedRedirect {
	offer := redirect.Offered(answer)
	switch {
	case offer.Host == "":
	case followRedirects == nil && !offer.BodyStays:
		return UnfollowedRedirect{offer.Host, ": set follow_redirects: true to follow redirects"}
	case followsRedirects(followRedirects) && offer.BodyStays:
		return UnfollowedRedirect{offer.Host, ", because a request body is not sent to another origin"}
	}
	return UnfollowedRedirect{}
}

// Hint is what an error of node nodeID adds about the redirect, or "" without one.
// The host stays out when the node reports a secret that masking by value would
// miss.
func (r UnfollowedRedirect) Hint(ctx context.Context, nodeID string) string {
	if r.host == "" {
		return ""
	}
	to := " to " + r.host
	if redact.Sealed(ctx, nodeID) {
		to = ""
	}
	return ". The server redirected" + to + " and the step did not follow" + r.reason
}

func followsRedirects(setting *bool) bool { return setting != nil && *setting }
