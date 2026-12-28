package node

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"time"

	"github.com/nanostack-dev/saltimbanque"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

const (
	// browserOutputSession is there only for a node that keeps its session.
	browserOutputSession = "session"
	// The session goes from node to node in the memory of the run.
	maxBrowserSessionBytes = 1 << 20
	browserSessionTimeout  = 10 * time.Second
	// A cookie or an entry of local storage that is shorter is a setting, such as a theme or a
	// time. To mask it would cover the same word everywhere in the report.
	minBrowserSessionSecret = 16
)

// One reference and nothing else: a session signs somebody in, so it is never part of a flow.
var browserSessionReference = regexp.MustCompile(`^\{\{\s*[^{}\n]+?\s*\}\}$`)

// savedSession reads the session that the node starts with. It is nil when the node names none.
func (v *browserValues) savedSession(data BrowserData) (*saltimbanque.StorageState, error) {
	if data.Session == "" {
		return nil, nil //nolint:nilnil // no session is not a failure
	}
	text, err := v.fill(data.Session)
	if err != nil {
		return nil, err
	}
	var state *saltimbanque.StorageState
	if len(text) > maxBrowserSessionBytes || json.Unmarshal([]byte(text), &state) != nil || state == nil {
		// Without the reason, which can quote the value.
		return nil, fmt.Errorf(
			"session: %s is not the session of a browser step with keep_session: true", data.Session,
		)
	}
	learnSession(v.ctx.Context(), state)
	redact.LearnSecret(v.ctx.Context(), text)
	return state, nil
}

// keepSession reads the cookies and the local storage of the browser, as the secret output
// session of the node.
func (n *BrowserNode) keepSession(ctx context.Context, page *saltimbanque.Page) (string, *spi.UserError) {
	readCtx, cancel := context.WithTimeout(ctx, browserSessionTimeout)
	defer cancel()
	state, err := page.Context().StorageState(readCtx)
	if err != nil {
		return "", browserError(ctx, fmt.Errorf("keep_session: %w", err), browserStepFailedCode)
	}
	text, err := json.Marshal(state)
	if err != nil {
		return "", browserError(ctx, fmt.Errorf("keep_session: %w", err), browserStepFailedCode)
	}
	if len(text) > maxBrowserSessionBytes {
		message := fmt.Sprintf("keep_session: the cookies and the local storage have %d bytes, at most %d",
			len(text), maxBrowserSessionBytes)
		return "", spi.NewUserError(browserValuesTooLargeCode, message, nil)
	}
	learnSession(ctx, state)
	redact.LearnOutput(ctx, n.GetID(), browserOutputSession, string(text))
	return string(text), nil
}

// learnSession masks each value of a session by itself too: a page or an answer can show one.
func learnSession(ctx context.Context, state *saltimbanque.StorageState) {
	var secrets []string
	add := func(value string) {
		if len(value) >= minBrowserSessionSecret {
			secrets = append(secrets, value)
		}
	}
	for _, cookie := range state.Cookies {
		add(cookie.Value)
	}
	for _, origin := range state.Origins {
		for _, entry := range origin.LocalStorage {
			add(entry.Value)
		}
	}
	redact.LearnSecret(ctx, secrets...)
}
