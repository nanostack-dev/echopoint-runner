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
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

// downloadStore keeps the files by step, and answers the one with the number i with fail[i].
type downloadStore struct {
	fail  map[int]error
	open  context.Context //nolint:containedctx // The life of the store.
	tried int
	files map[int]string
}

func (s *downloadStore) Open() context.Context {
	if s.open == nil {
		return context.Background()
	}
	return s.open
}

func (s *downloadStore) StoreBrowserDownload(
	ctx context.Context, _ string, step int, file node.BrowserDownloadFile,
) error {
	s.tried++
	if err := errors.Join(ctx.Err(), s.fail[step]); err != nil {
		return err
	}
	content, err := io.ReadAll(io.NewSectionReader(file.Content, 0, file.Size))
	if s.files == nil {
		s.files = map[int]string{}
	}
	s.files[step] = string(content)
	return err
}

// exportsPage has one link for each content, with the text of its number.
func exportsPage(t *testing.T, contents ...string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			for i := range contents {
				_, _ = fmt.Fprintf(w, `<a href="/%d" download="%d.txt">File %d.</a> `, i, i, i)
			}
			return
		}
		var i int
		if _, err := fmt.Sscanf(r.URL.Path, "/%d", &i); err == nil {
			_, _ = io.WriteString(w, contents[i])
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// downloadAll is a node that downloads each content, from step 1 on.
func downloadAll(server *httptest.Server, count int, settings string) string {
	var steps strings.Builder
	steps.WriteString(`{"goto":"/"}`)
	for i := range count {
		_, _ = fmt.Fprintf(&steps, `,{"click":{"text":"File %d."},"downloads":"f%d"}`, i, i)
	}
	return `{"base_url":"` + server.URL + `",` + settings + `"steps":[` + steps.String() + `]}`
}

func outcomes(result *node.BrowserExecutionResult) []string {
	var out []string
	for _, download := range result.Downloads {
		if download.Kept {
			out = append(out, "kept")
			continue
		}
		out = append(out, download.Omitted)
	}
	return out
}

func TestBrowserDownloadStore(t *testing.T) {
	host := browserHost(t)
	tooLarge := strings.Repeat("x", 50<<20+1)
	run := errors.New("the server is down")
	closed, closeStore := context.WithCancel(t.Context())
	closeStore()
	for name, tt := range map[string]struct {
		settings string
		contents []string
		secret   string
		store    downloadStore
		want     []string
		tried    int
	}{
		"files, one of them empty": {contents: []string{"a", ""}, want: []string{"kept", "kept"}, tried: 2},
		"none": {
			settings: `"keep_downloads":"none",`, contents: []string{"a"}, want: []string{"off"},
		},
		"one that is too large": {contents: []string{tooLarge, "b"}, want: []string{"too_large", "kept"}, tried: 1},
		"more than eight": {
			contents: strings.Split("abcdefghi", ""), tried: 8,
			want: []string{"kept", "kept", "kept", "kept", "kept", "kept", "kept", "kept", "too_many"},
		},
		"the secret of the run": {
			secret: "tok_live_1", contents: []string{"key,tok_live_1", "key,-", "\x00\x01"},
			want: []string{"may_show_secret", "kept", "may_show_secret"}, tried: 1,
		},
		"the secret, with all": {
			settings: `"keep_downloads":"all",`, secret: "tok_live_1", contents: []string{"key,tok_live_1"},
			want: []string{"kept"}, tried: 1,
		},
		"over the limit of the organization": {
			contents: []string{"a", "b"}, want: []string{"over_limit", "kept"}, tried: 2,
			store: downloadStore{fail: map[int]error{1: fmt.Errorf("413: %w", node.ErrBrowserDownloadOverLimit)}},
		},
		"a store that is down is asked once": {
			contents: []string{"a", "b"}, want: []string{"unavailable", "unavailable"}, tried: 1,
			store: downloadStore{fail: map[int]error{1: run}},
		},
		"a store that is closed": {
			contents: []string{"a"}, want: []string{"unavailable"}, store: downloadStore{open: closed},
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, server := t.Context(), exportsPage(t, tt.contents...)
			if tt.secret != "" {
				ctx = redact.WithLearner(ctx, redact.New(map[string]any{"token": tt.secret}, []string{"token"}))
			}
			result, err := runBrowserNode(node.WithBrowserDownloadStore(ctx, &tt.store), t, host,
				downloadAll(server, len(tt.contents), tt.settings), nil)
			require.NoError(t, err)
			assert.Equal(t, tt.want, outcomes(result))
			assert.Equal(t, tt.tried, tt.store.tried)
			for i, download := range result.Downloads {
				assert.EqualValues(t, len(tt.contents[i]), download.Bytes)
				if download.Kept {
					assert.Equal(t, tt.contents[i], tt.store.files[download.Step])
				}
			}
		})
	}
}

// The file that led to a failure is the one that a person wants to open.
func TestBrowserDownloadStore_AFailedNodeKeepsItsFiles(t *testing.T) {
	host, server, store := browserHost(t), exportsPage(t, "a"), &downloadStore{}
	data := strings.TrimSuffix(downloadAll(server, 1, ""), "]}") + `,{"expect":{"text":"Paid"},"timeout_ms":50}]}`
	result, err := runBrowserNode(node.WithBrowserDownloadStore(t.Context(), store), t, host, data, nil)
	require.Error(t, err)
	assert.Equal(t, []string{"kept"}, outcomes(result))
	assert.Equal(t, map[int]string{1: "a"}, store.files)
}

// A secret that a later step reads can be in a file from before.
func TestBrowserDownloadStore_ASecretThatIsReadAfterTheDownload(t *testing.T) {
	host, store := browserHost(t), &downloadStore{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`<a href="data:,key%20minted-key-1" download="key.txt">Key</a><b>minted-key-1</b>`))
	}))
	t.Cleanup(server.Close)
	ctx := redact.WithLearner(t.Context(), &redact.Redactor{})
	result, err := runBrowserNode(node.WithBrowserDownloadStore(ctx, store), t, host,
		`{"steps":[{"goto":"`+server.URL+`"},{"click":{"text":"Key"},"downloads":"key"},
			{"read":{"css":"b"},"save_as":"key","secret":true}]}`, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"may_show_secret"}, outcomes(result))
	assert.Zero(t, store.tried)
}

func TestBrowserData_KeepDownloads(t *testing.T) {
	_, err := decodeBrowser(t, `{"keep_downloads":"some","steps":[{"goto":"https://x.test"}]}`)
	require.ErrorContains(t, err, `keep_downloads "some" is not one of without_secrets, all, none`)
}
