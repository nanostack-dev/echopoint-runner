package node

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"syscall"

	"github.com/nanostack-dev/echopoint-runner/internal/redirect"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// classifyRequestError turns a transport-level failure from an outbound request
// node into a UserError with a stable code and a clean, user-facing message.
//
// These failures originate from the user's target endpoint or their network
// configuration (DNS, connection, TLS, timeout), not from the runner, so the
// raw Go error (e.g. `Post "https://...": dial tcp: lookup host: no such host`)
// is replaced with something actionable and the failure is classified as a
// UserError. Anything the classifier doesn't recognize falls back to a generic
// REQUEST_FAILED naming the host.
//
// Every branch authors its own message from the host, never from the raw error:
// the raw error carries the full URL, query string included, and a UserError's
// Message is what both the node result and the failure log line report.
//
// The Cause is the transport error without its *url.Error wrapper. Error()
// appends the Cause to the Message, and that text reaches the node.failed event
// and the execution error_message. The wrapper repeats the URL Go escaped, a
// form of a secret the redactor may not recognize; the inner error keeps the
// transport detail, such as "connection reset by peer", that failure triage
// needs. The code is classified on the full error, so it does not change.
func classifyRequestError(rawURL string, err error) *spi.UserError {
	userErr := classifyTransportError(rawURL, err)
	userErr.Cause = withoutURL(err)
	return userErr
}

// withoutURL returns the error a *url.Error in err's chain wraps, or err when
// the chain holds none.
func withoutURL(err error) error {
	if urlErr, ok := errors.AsType[*url.Error](err); ok && urlErr.Err != nil {
		return urlErr.Err
	}
	return err
}

func classifyTransportError(rawURL string, err error) *spi.UserError {
	host := requestHost(rawURL)
	if hop, ok := errors.AsType[*redirect.HopError](err); ok {
		host = hop.Host
	}

	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr):
		return spi.NewUserError(
			"DNS_RESOLUTION_FAILED",
			fmt.Sprintf("Could not resolve host %q", dnsErr.Name),
			err,
		)
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return spi.NewUserError(
			"REQUEST_TIMEOUT",
			fmt.Sprintf("Request to %s timed out", host),
			err,
		)
	case errors.Is(err, syscall.ECONNREFUSED):
		return spi.NewUserError(
			"CONNECTION_REFUSED",
			fmt.Sprintf("Connection refused by %s", host),
			err,
		)
	case isTLSError(err):
		return spi.NewUserError(
			"TLS_ERROR",
			fmt.Sprintf("TLS handshake with %s failed", host),
			err,
		)
	}

	// net/http refuses some requests before it dials, and wraps that refusal
	// in a *url.Error, which is a net.Error. Classed as CONNECTION_FAILED, a
	// header name that is not an HTTP token read "Could not connect to <host>",
	// and suites and gates reran it as a network failure (2026-11-20 postmortem,
	// infra docs/postmortems/2026-11-21-gate-flows-pinned-role-rename.md).
	if refusedBeforeSending(err) {
		return spi.NewUserError(
			"INVALID_REQUEST",
			fmt.Sprintf(
				"Request to %s was not sent: it is invalid (check header names, header values and the URL scheme)",
				host,
			),
			err,
		)
	}

	if _, ok := errors.AsType[net.Error](err); ok {
		return spi.NewUserError(
			"CONNECTION_FAILED",
			fmt.Sprintf("Could not connect to %s", host),
			err,
		)
	}

	return spi.NewUserError("REQUEST_FAILED", fmt.Sprintf("Request to %s failed", host), err)
}

// requestHost is the part of a target URL that is safe to name in a message:
// the query string, where a secret is most often carried, is left out.
func requestHost(rawURL string) string {
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		return u.Host
	}
	unparseable, _, _ := strings.Cut(rawURL, "?")
	return unparseable
}

// refusedBeforeSending reports an error net/http returns, as plain text, for a
// request it refuses to send: nothing was dialed, so a retry fails the same way.
func refusedBeforeSending(err error) bool {
	text := withoutURL(err).Error()
	for _, prefix := range []string{
		"net/http: invalid header field name",
		"net/http: invalid header field value",
		"net/http: invalid trailer",
		"net/http: invalid method",
		"unsupported protocol scheme",
		"http: no Host in request URL",
	} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isTLSError(err error) bool {
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return true
	}
	var recordErr tls.RecordHeaderError
	return errors.As(err, &recordErr)
}

// callErrorClass is the HTTP call error class of a transport failure.
func callErrorClass(rawURL string, err error) spi.HTTPCallErrorClass {
	switch classifyRequestError(rawURL, err).Code {
	case "DNS_RESOLUTION_FAILED":
		return spi.HTTPCallErrorDNS
	case "REQUEST_TIMEOUT":
		return spi.HTTPCallErrorTimeout
	case "TLS_ERROR":
		return spi.HTTPCallErrorTLS
	default:
		return spi.HTTPCallErrorConnect
	}
}
