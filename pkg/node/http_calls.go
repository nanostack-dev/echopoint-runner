package node

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"sync"

	"github.com/nanostack-dev/echopoint-runner/pkg/httpcall"
)

type callTransport struct {
	inner       http.RoundTripper
	nodeID      string
	urlTemplate string
	stream      bool
}

func recordingClient(nodeID, urlTemplate string, stream, followRedirects bool) *http.Client {
	client := targetHTTPClient(followRedirects)
	transport := client.Transport
	if transport == nil {
		transport = http.DefaultTransport
	}
	client.Transport = callTransport{inner: transport, nodeID: nodeID, urlTemplate: urlTemplate, stream: stream}
	return client
}

func (t callTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if err := httpcall.Wait(req.Context()); err != nil {
		return nil, err
	}
	call, err := httpcall.Start(req.Context(), httpcall.Target{
		NodeID: t.nodeID, Method: req.Method, URL: req.URL.String(), URLTemplate: t.urlTemplate,
	})
	if err != nil {
		return nil, err
	}
	outcome := httpcall.Outcome{}
	if !t.stream {
		outcome.ResponseBytes = new(int64)
	}
	peer := &remotePeer{}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), peer.trace()))
	// GetBody is there for redirects. With it, net/http would also send a request
	// again by itself, and that second call would be in no record.
	req.GetBody = nil
	resp, err := t.inner.RoundTrip(req)
	outcome.RemoteAddr = peer.addr()
	if err != nil {
		outcome.TransportError = callErrorClass(req.URL.String(), err)
		call.Finish(outcome)
		return resp, err
	}
	outcome.StatusCode = resp.StatusCode
	resp.Body = &callBody{ReadCloser: resp.Body, call: call, outcome: outcome}
	return resp, nil
}

type callBody struct {
	io.ReadCloser

	call    *httpcall.Call
	outcome httpcall.Outcome
}

func (b *callBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.outcome.ResponseBytes != nil {
		*b.outcome.ResponseBytes += int64(n)
	}
	if errors.Is(err, io.EOF) {
		b.finish()
	}
	return n, err
}

// Close finishes a call whose body was not read to the end. A body read to the
// end finished at EOF, so the node's own processing is not counted.
func (b *callBody) Close() error {
	b.finish()
	return b.ReadCloser.Close()
}

func (b *callBody) finish() {
	b.call.Finish(b.outcome)
	b.call = nil
}

// remotePeer captures the address of the connection a request went out on.
type remotePeer struct {
	mu     sync.Mutex
	remote string
}

func (p *remotePeer) trace() *httptrace.ClientTrace {
	return &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn == nil || info.Conn.RemoteAddr() == nil {
				return
			}
			p.mu.Lock()
			p.remote = info.Conn.RemoteAddr().String()
			p.mu.Unlock()
		},
	}
}

func (p *remotePeer) addr() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.remote
}
