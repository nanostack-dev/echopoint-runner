package runner_test

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/nanostack-dev/echopoint-runner/pkg/node"
	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/runner"
)

// videoSizes counts the bytes of each video that a node sends.
type videoSizes struct {
	mu    sync.Mutex
	sizes map[string][]int64
}

func (v *videoSizes) SaveBrowserVideo(_ context.Context, nodeID string, video node.BrowserVideoFile) error {
	size, err := io.Copy(io.Discard, io.NewSectionReader(video.Content, 0, video.Size+1))
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.sizes == nil {
		v.sizes = map[string][]int64{}
	}
	v.sizes[nodeID] = append(v.sizes[nodeID], size)
	return err
}

func filmed(settings, node string) string {
	return strings.Replace(node, `"data":{`, `"data":{"video":`+settings+`,`, 1)
}

func TestRun_ParallelBrowserNodesHaveTheirOwnVideos(t *testing.T) {
	place := &videoSizes{}
	first := filmed(`true`, uiNode("", `{"screenshot":"page"}`))
	second := strings.Replace(first, `"id":"ui"`, `"id":"ui-2"`, 1)
	fields, _, err := runBrowserFlow(
		t,
		secretPage("nothing", ""),
		first+","+second,
		"",
		runner.WithBrowserVideos(place),
	)
	require.NoError(t, err)
	require.Len(t, place.sizes, 2)
	require.Len(t, place.sizes["ui"], 1)
	require.Len(t, place.sizes["ui-2"], 1)
	video, ok := fields["video"].(map[string]any)
	require.True(t, ok)
	assert.InDelta(t, place.sizes["ui"][0], video["size"], 0)
}

// The result of a loop has none of the results of its steps, so a video there would be for
// nobody. The step runs without it.
func TestRun_ABrowserNodeInALoopHasNoVideo(t *testing.T) {
	place := &videoSizes{}
	body := filmed(`true`, uiNode("", `{"screenshot":"page"}`))
	_, reported, err := runBrowserFlow(
		t,
		secretPage("nothing", ""),
		`{"id":"rounds","type":"loop","data":{"items":[1,2],
		"body":{"name":"body","version":"1.0","nodes":[`+body+`],"edges":[]}},"assertions":[],"outputs":[]}`,
		"",
		runner.WithBrowserVideos(place),
	)
	require.NoError(t, err)
	assert.Contains(t, reported, `"iterations":2`)
	assert.Empty(t, place.sizes)
}

// What the runner writes about a video is no secret, however short the secrets of the run are,
// and stays in the sealed report of a node that uses a secret too short to find.
func TestRun_SecretsLeaveTheFieldsOfTheVideo(t *testing.T) {
	for name, tt := range map[string]struct{ nodes, edges, settings string }{
		"short secret inputs": {uiNode("", `{"screenshot":"page"}`), "", `{"with_secrets":true}`},
		"a sealed node": {mintNode + "," + uiNode("", `{"fill":{"label":"PIN"},"value":"{{mint.pin}}"}`),
			`{"id":"e","source":"mint","target":"ui"}`, `{"with_secrets":true}`},
	} {
		t.Run(name, func(t *testing.T) {
			place := &videoSizes{}
			at := strings.Index(tt.nodes, `{"id":"ui"`)
			nodes := tt.nodes[:at] + filmed(tt.settings, tt.nodes[at:])
			fields, _, err := runBrowserFlow(t, secretPage("nothing", ""), nodes, tt.edges,
				runner.WithBrowserVideos(place), runner.WithSecretInputKeys([]string{"WORD", "NUMBER"}))
			require.NoError(t, err)
			require.Len(t, place.sizes["ui"], 1)
			video, ok := fields["video"].(map[string]any)
			require.True(t, ok, "got %v", fields["video"])
			assert.Equal(t, "video/mp4", video["content_type"])
			assert.InDelta(t, place.sizes["ui"][0], video["size"], 0)
			assert.Equal(t, name == "a sealed node", fields["steps"] == nil)
		})
	}
	t.Run("the reason", func(t *testing.T) {
		fields, _, err := runBrowserFlow(
			t,
			secretPage("nothing", ""),
			filmed(`true`, uiNode("", `{"screenshot":"page"}`)),
			"",
			runner.WithBrowserVideos(&videoSizes{}),
			runner.WithSecretInputKeys([]string{"WORD"}),
		)
		require.NoError(t, err)
		assert.Equal(t, map[string]any{"omitted": "may_show_secret"}, fields["video"])
		assert.NotContains(t, fields["title"], redact.Mask)
	})
}
