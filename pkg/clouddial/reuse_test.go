package clouddial_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/nanostack-dev/echopoint-runner/pkg/clouddial"
	"github.com/stretchr/testify/require"
)

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// A pool per client would open a connection, and leave one idle, for every request of a flow.
func TestClientsShareOneConnectionPool(t *testing.T) {
	first, second := clouddial.Client(), clouddial.Client()

	require.NotSame(t, first, second)
	require.Same(t, first.Transport, second.Transport)
}

// Request nodes wrap the transport of the client they get.
func TestChangingOneClientLeavesTheNextUnchanged(t *testing.T) {
	first := clouddial.Client()
	first.Transport = roundTripper(func(*http.Request) (*http.Response, error) { return nil, io.EOF })
	first.CheckRedirect = nil

	next := clouddial.Client()

	require.IsType(t, &http.Transport{}, next.Transport)
	require.NotNil(t, next.CheckRedirect)
}
