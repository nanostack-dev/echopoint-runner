package redirect

import (
	"net/http"
	"net/url"
)

// hiddenLocation holds a Location that is no address while net/http looks at
// the response. It is not a canonical name, so no header of a response has it.
const hiddenLocation = "unreadable location"

// HopError is the failure of a request that a redirect led to: at least one
// server had answered before it.
type HopError struct {
	// Host is the host, with its port if the URL names one, of the failed request.
	Host string
	// Method and Header are what that request was sent with. A redirect can have
	// changed the method, and left an idempotency key behind.
	Method string
	Header http.Header
	Err    error
}

func (e *HopError) Error() string { return e.Err.Error() }

func (e *HopError) Unwrap() error { return e.Err }

// Do sends req with client, and differs from client.Do in two ways.
//
// A redirect whose Location cannot be read as an address is the response, as
// one without a Location is. net/http would fail instead, whatever the policy,
// and repeat the Location in its error.
//
// A request that fails after a redirect fails with a HopError.
func Do(client *http.Client, req *http.Request) (*http.Response, error) {
	chain := &chainTransport{inner: client.Transport}
	if chain.inner == nil {
		chain.inner = http.DefaultTransport
	}
	watched := *client
	watched.Transport = chain
	resp, err := watched.Do(req) //nolint:gosec // the author of a flow names its targets
	if resp != nil {
		if location, hidden := resp.Header[hiddenLocation]; hidden {
			resp.Header["Location"] = location
			delete(resp.Header, hiddenLocation)
		}
	}
	if failed := chain.failed; err != nil && failed != nil {
		return resp, &HopError{Host: failed.URL.Host, Method: failed.Method, Header: failed.Header, Err: err}
	}
	return resp, err
}

// chainTransport sees the requests of one Do, one after the other.
type chainTransport struct {
	inner    http.RoundTripper
	answered bool
	// failed is the request after a redirect that got no answer.
	failed *http.Request
}

func (t *chainTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		if t.answered {
			t.failed = req
		}
		return resp, err
	}
	t.answered = true
	if location := resp.Header.Get("Location"); location != "" {
		if _, unreadable := url.Parse(location); unreadable != nil {
			resp.Header[hiddenLocation] = resp.Header["Location"]
			delete(resp.Header, "Location")
		}
	}
	return resp, nil
}
