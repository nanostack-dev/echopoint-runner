package node_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
)

// downloadShelf keeps what the steps of a node download, and fails after reading limit bytes.
type downloadShelf struct {
	limit int64
	fail  error
	saved map[string]string
}

func (s *downloadShelf) SaveBrowserDownload(_ context.Context, nodeID string, step int, content io.Reader) error {
	if s.fail != nil {
		_, _ = io.CopyN(io.Discard, content, s.limit)
		return s.fail
	}
	got, err := io.ReadAll(content)
	if s.saved == nil {
		s.saved = map[string]string{}
	}
	s.saved[fmt.Sprintf("%s %d", nodeID, step)] = string(got)
	return err
}

func filesPage(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<title>Files</title><a href="/a" download="receipt.pdf">Receipt</a>
			<a href="/b" download="receipt.pdf">Copy</a><a href="/big" download="big.bin">Big</a>`))
	})
	for path, content := range map[string]string{"/a": "first", "/b": "the second"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(content)) })
	}
	mux.HandleFunc("/big", func(w http.ResponseWriter, _ *http.Request) {
		part := []byte(strings.Repeat("x", 1<<20))
		for range 65 {
			if _, err := w.Write(part); err != nil {
				return
			}
		}
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestBrowserDownloads_TheContentGoesToThePlaceOfTheRun(t *testing.T) {
	host, server := browserHost(t), filesPage(t)
	data := `{"base_url":"` + server.URL + `","steps":[{"goto":"/"},
		{"click":{"text":"Receipt"},"downloads":"one"},{"click":{"text":"Copy"},"downloads":"two"}]}`
	kept := &downloadShelf{}
	for name, place := range map[string]node.BrowserDownloads{
		"no place":            nil,
		"a place":             kept,
		"a place that is bad": &downloadShelf{fail: errors.New("the disk is full"), limit: 3},
	} {
		t.Run(name, func(t *testing.T) {
			result, err := runBrowserNode(node.WithBrowserDownloads(t.Context(), place), t, host, data, nil)
			require.NoError(t, err)
			require.Len(t, result.Downloads, 2)
			assert.Equal(t, "receipt.pdf", result.Downloads[1].File)
			assert.EqualValues(t, len("first"), result.Downloads[0].Bytes)
			assert.EqualValues(t, len("the second"), result.Downloads[1].Bytes)
		})
	}
	assert.Equal(t, map[string]string{"ui 1": "first", "ui 2": "the second"}, kept.saved)
}

func TestBrowserDownloads_AFileOverTheLimitFailsTheStepAndIsNotSaved(t *testing.T) {
	host, server, kept := browserHost(t), filesPage(t), &downloadShelf{}
	_, err := runBrowserNode(node.WithBrowserDownloads(t.Context(), kept), t, host,
		`{"base_url":"`+server.URL+`","steps":[{"goto":"/"},{"click":{"text":"Big"},"downloads":"big"}]}`, nil)
	require.ErrorContains(t, err, "larger than 67108864 bytes")
	assert.Empty(t, kept.saved)
}
