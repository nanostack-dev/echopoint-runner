package controlplane

import "crypto/tls"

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
