package node_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

func TestRecordingClient_FinishesTheCallAtEndOfBody(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("hello"))
	}))
	defer server.Close()
	collector := httpcall.NewCollector()
	ctx := httpcall.WithCollector(context.Background(), collector)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/x", nil)
	require.NoError(t, err)

	resp, err := node.RecordingClientForTest("get", "{{base}}/x").Do(req)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)

	groups := collector.Groups()
	require.Len(t, groups, 1, "the call is recorded at EOF, before the body is closed")
	assert.Equal(t, []int64{5}, groups[0].ResponseBytes)

	require.NoError(t, resp.Body.Close())
	assert.Equal(t, 1, collector.Groups()[0].Count(), "closing after EOF does not record it twice")
}

func TestPacingCancelledBeforeSendDoesNotRecordACall(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	collector := httpcall.NewCollector()
	ctx := httpcall.WithPacer(context.Background(), httpcall.NewPacer(time.Hour))
	require.NoError(t, httpcall.Wait(ctx))
	ctx = httpcall.WithCollector(ctx, collector)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Millisecond)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	resp, err := node.RecordingClientForTest("get", server.URL).Do(req)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Zero(t, hits.Load())
	assert.Empty(t, collector.Groups())
}

func TestRecordingClient_ReportsTheConnectedAddressToTheObserver(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("abc"))
	}))
	defer server.Close()
	var events []httpcall.Event
	collector := httpcall.NewCollector()
	ctx := httpcall.WithObserver(httpcall.WithCollector(context.Background(), collector),
		func(call httpcall.Event) { events = append(events, call) })
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+"/items?token=secret", nil)
	require.NoError(t, err)

	resp, err := node.RecordingClientForTest("create", "{{base}}/items?token={{token}}").Do(req)
	require.NoError(t, err)
	_, err = io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)
	port, err := strconv.Atoi(serverURL.Port())
	require.NoError(t, err)
	require.Len(t, events, 1)
	call := events[0]
	assert.Equal(t, "create", call.NodeID)
	assert.Equal(t, http.MethodPost, call.Method)
	assert.Equal(t, "127.0.0.1", call.Host, "the host carries no port")
	assert.Equal(t, port, call.Port)
	assert.Equal(t, "/items", call.PathTemplate, "the query string is never reported")
	assert.Equal(t, "127.0.0.1", call.RemoteIP)
	assert.Equal(t, http.StatusCreated, call.StatusCode)
	require.NotNil(t, call.ResponseBytes)
	assert.Equal(t, int64(3), *call.ResponseBytes)
	assert.Equal(t, []string{net.JoinHostPort("127.0.0.1", serverURL.Port())}, collector.Groups()[0].RemoteAddresses)
}

func TestRecordingClient_ReportsNoAddressWhenTheDialFails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	address := listener.Addr().String()
	require.NoError(t, listener.Close())
	var events []httpcall.Event
	ctx := httpcall.WithObserver(context.Background(), func(call httpcall.Event) { events = append(events, call) })
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/", nil)
	require.NoError(t, err)

	resp, err := node.RecordingClientForTest("get", "http://"+address+"/").Do(req)
	if resp != nil {
		require.NoError(t, resp.Body.Close())
	}
	require.Error(t, err)

	require.Len(t, events, 1)
	assert.Empty(t, events[0].RemoteIP)
	assert.Equal(t, 0, events[0].StatusCode)
	assert.Equal(t, spi.HTTPCallErrorConnect, events[0].TransportError)
	_, port, _ := net.SplitHostPort(address)
	assert.Equal(t, port, strconv.Itoa(events[0].Port), "the URL's port stands in for the connection's")
}
