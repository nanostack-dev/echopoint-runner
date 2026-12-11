package node

import (
	"net/http"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/nanostack-dev/echopoint-runner/pkg/netdial"
)

// nodeHTTPClient is the client for calls to the Echopoint control plane, such
// as the webhook and email wait polls. It dials the host network.
func nodeHTTPClient() *http.Client {
	if !clouddial.Job() {
		return &http.Client{}
	}
	return clouddial.Client()
}

// targetHTTPClient is the client for the flow's own targets (request and SSE
// steps). On a self-hosted runner with a private network dialer installed, it
// dials through that network; a Cloud job never uses one.
func targetHTTPClient() *http.Client {
	if clouddial.Job() {
		return clouddial.Client()
	}
	transport := netdial.Transport()
	if transport == nil {
		return &http.Client{}
	}
	return &http.Client{Transport: transport}
}
