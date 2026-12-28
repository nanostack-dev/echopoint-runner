package runner_test

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

type countedDownloads struct{ nodes []string }

func (c *countedDownloads) SaveBrowserDownload(_ context.Context, nodeID string, _ int, content io.Reader) error {
	c.nodes = append(c.nodes, nodeID)
	_, err := io.Copy(io.Discard, content)
	return err
}

// The result of a loop has none of the results of its steps, so nobody could name the file.
func TestRun_OnlyABrowserNodeAtTheTopSavesItsDownloads(t *testing.T) {
	page := secretPage(
		"nothing",
		`document.body.insertAdjacentHTML("beforeend", "<a href='/' download='a.txt'>get</a>")`,
	)
	browser := uiNode("", `{"click":{"text":"get"},"downloads":"report"}`)
	loop := `{"id":"rounds","type":"loop","data":{"items":[1,2],
		"body":{"name":"body","version":"1.0","nodes":[` + browser + `],"edges":[]}},"assertions":[],"outputs":[]}`
	for nodes, want := range map[string][]string{browser: {"ui"}, loop: nil} {
		place := &countedDownloads{}
		_, _, err := runBrowserFlow(t, page, nodes, "", runner.WithBrowserDownloads(place))
		require.NoError(t, err)
		assert.Equal(t, want, place.nodes)
	}
}
