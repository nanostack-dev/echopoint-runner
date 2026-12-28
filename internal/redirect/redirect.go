// Package redirect decides where a redirect may lead, and what goes along.
//
// net/http removes only a few known headers when a redirect leaves a host. A
// custom header such as X-Api-Key, and a Referer with the whole earlier URL,
// go to the next host. Every client of the runner that carries a credential
// therefore uses one of these policies as its http.Client.CheckRedirect.
package redirect

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// maxFollowed is how many redirects one request follows.
const maxFollowed = 10

// CodeTooManyRedirects is the error code of a request that was redirected more
// than maxFollowed times.
const CodeTooManyRedirects = "TOO_MANY_REDIRECTS"

const (
	schemeHTTP  = "http"
	schemeHTTPS = "https"
)

// harmlessHeaders are the only headers that go along to another origin. A body
// never does, so Content-Type stays behind too.
//
//nolint:gochecknoglobals // immutable lookup table
var harmlessHeaders = []string{"Accept", "Accept-Language", "User-Agent"}

// Stop follows no redirect: the 3xx is the response.
func Stop(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

// FollowLeavingHeadersAtOrigin follows a redirect to any http or https address.
// At the origin of the first request it sends everything again. To another
// origin only harmlessHeaders go along, also for the rest of the chain. A
// redirect that would take a body there, or that leads to no web address, is
// the response.
func FollowLeavingHeadersAtOrigin(next *http.Request, sent []*http.Request) error {
	if err := withinLimit(sent); err != nil {
		return err
	}
	if !onTheWeb(next.URL) {
		return http.ErrUseLastResponse
	}
	last := sent[len(sent)-1]
	if keepsRequest(next.Response.StatusCode, last.Method) {
		if err := sendAgain(next, last); err != nil {
			return err
		}
	}
	if staysAtOrigin(next, sent) {
		keepOwnCredentials(next, sent[0])
		return nil
	}
	if next.ContentLength != 0 {
		return http.ErrUseLastResponse
	}
	next.URL.User = nil
	for name := range next.Header {
		if !slices.Contains(harmlessHeaders, http.CanonicalHeaderKey(name)) {
			delete(next.Header, name)
		}
	}
	return nil
}

// WithinOrigin follows a redirect only at the origin of the first request, and
// returns any other 3xx as the response. It is for calls to Echopoint: they
// carry a key or a job token, and no other host has a use for them.
func WithinOrigin(next *http.Request, sent []*http.Request) error {
	if !staysAtOrigin(next, sent) {
		return http.ErrUseLastResponse
	}
	if err := withinLimit(sent); err != nil {
		return err
	}
	keepOwnCredentials(next, sent[0])
	return nil
}

// Offer is where an answer redirects to.
type Offer struct {
	// Host is the host, with its port if the Location names one. It is empty when
	// the answer leads to no web address, as an answer that is no redirect does.
	Host string
	// BodyStays says that FollowLeavingHeadersAtOrigin does not go there, because
	// it would take the body of the request to another origin.
	BodyStays bool
}

// Offered returns where answer, which was not followed, redirects to.
func Offered(answer *http.Response) Offer {
	location := answer.Header.Get("Location")
	if location == "" || answer.Request == nil {
		return Offer{}
	}
	switch answer.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
	default:
		return Offer{}
	}
	request := answer.Request
	target, err := request.URL.Parse(location)
	if err != nil || !onTheWeb(target) {
		return Offer{}
	}
	takesBody := request.ContentLength != 0 && keepsRequest(answer.StatusCode, request.Method)
	return Offer{Host: target.Host, BodyStays: takesBody && !sameOrigin(request.URL, target)}
}

func withinLimit(sent []*http.Request) error {
	if len(sent) <= maxFollowed {
		return nil
	}
	return spi.NewUserError(CodeTooManyRedirects,
		fmt.Sprintf("Request to %s was redirected more than %d times", sent[0].URL.Host, maxFollowed), nil)
}

func onTheWeb(address *url.URL) bool {
	return address.Host != "" && (address.Scheme == schemeHTTP || address.Scheme == schemeHTTPS)
}

// keepsRequest reports whether the request after a redirect has the method and
// the body of the one before, by the rules that browsers follow
// (https://fetch.spec.whatwg.org/#http-redirect-fetch). Any other becomes a GET
// without a body; after a 303 a HEAD stays a HEAD.
func keepsRequest(status int, method string) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound:
		return !strings.EqualFold(method, http.MethodPost)
	case http.StatusSeeOther:
		return false
	default:
		return true
	}
}

// sendAgain gives next the method and the body of last. net/http makes a PUT or
// a DELETE a GET after a 301 or 302, and a test would then pass although the
// server never got its request.
func sendAgain(next, last *http.Request) error {
	next.Method = last.Method
	if last.GetBody == nil || next.GetBody != nil {
		return nil
	}
	body, err := last.GetBody()
	if err != nil {
		return err
	}
	next.Body, next.GetBody, next.ContentLength = body, last.GetBody, last.ContentLength
	next.Header = last.Header.Clone()
	return nil
}

// keepOwnCredentials leaves next with the credentials of the first request: a
// name and password in a Location are not used, and the Referer that net/http
// adds goes. A Referer that the request set itself is one of its headers.
func keepOwnCredentials(next, first *http.Request) {
	next.URL.User = first.URL.User
	if first.Header.Get("Referer") == "" {
		next.Header.Del("Referer")
	}
}

// staysAtOrigin reports whether no hop of the chain left the origin of the
// first request. A chain that left and came back has left: the other host
// chose the address that it came back to.
func staysAtOrigin(next *http.Request, sent []*http.Request) bool {
	for i, request := range sent {
		to := next
		if i+1 < len(sent) {
			to = sent[i+1]
		}
		if !sameOrigin(request.URL, to.URL) {
			return false
		}
	}
	return true
}

// sameOrigin reports whether both addresses have one scheme, host and port. The
// step from http to https of one host, both at their default port, counts as
// the same origin: a site that moves its visitors to https is still that site.
func sameOrigin(from, to *url.URL) bool {
	if !sameHost(from.Hostname(), to.Hostname()) {
		return false
	}
	if from.Scheme == to.Scheme {
		return port(from) == port(to)
	}
	return from.Scheme == schemeHTTP && port(from) == defaultPort(schemeHTTP) &&
		to.Scheme == schemeHTTPS && port(to) == defaultPort(schemeHTTPS)
}

// sameHost ignores the case of ASCII names only. strings.EqualFold also takes
// two Greek names that differ in ς and σ for one, and they are two hosts in DNS.
func sameHost(from, to string) bool {
	return from == to || isASCII(from) && isASCII(to) && strings.EqualFold(from, to)
}

func isASCII(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return r > unicode.MaxASCII })
}

func port(address *url.URL) string {
	if explicit := address.Port(); explicit != "" {
		return explicit
	}
	return defaultPort(address.Scheme)
}

func defaultPort(scheme string) string {
	if scheme == schemeHTTPS {
		return "443"
	}
	return "80"
}
