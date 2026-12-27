package controlplane

import (
	"crypto/tls"
	"net/http"
	"time"
)

// SetBackoff replaces the client's retry spacing, so a test of the retry
// budget does not wait on the production backoff.
func SetBackoff(c *Client, backoff Backoff) {
	c.backoff = backoff
}

// SetLiveness replaces the client's transport with one built from liveness, so
// a test of a stalled connection does not wait on the production timeouts.
func SetLiveness(c *Client, liveness Liveness, tlsConfig *tls.Config) {
	transport := newTransport(liveness)
	transport.TLSClientConfig = tlsConfig
	c.httpClient.Transport = transport
}

// SetVideoLimits replaces the limits of a video upload, so that a test of a silent server does
// not wait for the production ones.
func SetVideoLimits(c *Client, budget, answer time.Duration, tlsConfig *tls.Config) {
	c.videoLimits.budget, c.videoLimits.answer = budget, answer
	c.videoLimits.backoff = Backoff{Initial: time.Millisecond}
	c.videoClient = newVideoClient(c.videoLimits)
	if transport, ok := c.videoClient.Transport.(*http.Transport); ok {
		transport.TLSClientConfig = tlsConfig
	}
}
