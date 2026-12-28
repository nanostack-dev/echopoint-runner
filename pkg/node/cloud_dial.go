package node

import (
	"net/http"

	"github.com/nanostack-dev/echopoint-runner/internal/redirect"
	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
)

// nodeHTTPClient is the client for calls to the Echopoint control plane, such
// as the webhook and email wait polls. It dials the host network. The calls
// carry the job token, so a redirect to another origin is not followed.
func nodeHTTPClient() *http.Client {
	if !clouddial.Job() {
		return &http.Client{CheckRedirect: redirect.WithinOrigin}
	}
	return clouddial.Client()
}

// targetHTTPClient is the client for the flow's own targets (request and SSE
// steps). On a self-hosted runner with a private network dialer installed, it
// dials through that network; a Cloud job never uses one.
//
// followRedirects is the setting of the step. Every redirect that it follows is
// dialed the same way.
func targetHTTPClient(followRedirects bool) *http.Client {
	client := &http.Client{}
	if clouddial.Job() {
		client = clouddial.Client()
	} else if transport := netdial.Transport(); transport != nil {
		client.Transport = transport
	}
	client.CheckRedirect = redirect.Stop
	if followRedirects {
		client.CheckRedirect = redirect.FollowLeavingHeadersAtOrigin
	}
	return client
}
