package node

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strings"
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
	// A shorter word of a session is a setting, such as a theme or a language. To mask it would
	// cover the same word everywhere in the report. A cookie that no script can read is seldom one.
	minBrowserSessionSecret  = 16
	minBrowserHTTPOnlySecret = redact.MinLearnedLength
	// A longer one cannot be searched for in a page in time, and no page shows it.
	maxBrowserCoveredSecret = 4096
)

// One reference and nothing else: a session signs somebody in, so it is never part of a flow.
var browserSessionReference = regexp.MustCompile(`^\{\{\s*[^{}\n]+?\s*\}\}$`)

// savedSession reads the session that the node starts with. It is nil when the node names none.
// The value is a secret of the run also when it is no session, because the report has it.
func (v *browserValues) savedSession(nodeID string, data BrowserData) (*saltimbanque.StorageState, error) {
	if data.Session == "" {
		return nil, nil //nolint:nilnil // no session is not a failure
	}
	text, err := v.fill(data.Session)
	if err != nil {
		return nil, err
	}
	redact.LearnDocument(v.ctx.Context(), text)
	var state saltimbanque.StorageState
	if len(text) > maxBrowserSessionBytes || json.Unmarshal([]byte(text), &state) != nil ||
		state.Cookies == nil || state.Origins == nil {
		// Without the reason, which can quote the value.
		return nil, fmt.Errorf(
			"session: %s is not the session of a browser step with keep_session: true", data.Session,
		)
	}
	if !learnSession(v.ctx.Context(), &state) {
		redact.Seal(v.ctx.Context(), nodeID)
	}
	return &state, nil
}

// keepSession reads the cookies and the local storage of the browser, as the secret output
// session of the node. When it cannot tell what is secret in them, the report of the node is
// sealed: the page may have shown it.
func (n *BrowserNode) keepSession(ctx context.Context, page *saltimbanque.Page) (string, *spi.UserError) {
	readCtx, cancel := context.WithTimeout(ctx, browserSessionTimeout)
	defer cancel()
	state, err := page.Context().StorageState(readCtx)
	if err != nil {
		redact.Seal(ctx, n.GetID())
		return "", browserError(ctx, fmt.Errorf("keep_session: %w", err), browserStepFailedCode)
	}
	if !learnSession(ctx, state) {
		redact.Seal(ctx, n.GetID())
	}
	// Both are there, which tells a session from another JSON object.
	state.Cookies = append([]saltimbanque.Cookie{}, state.Cookies...)
	state.Origins = append([]saltimbanque.OriginStorage{}, state.Origins...)
	text, err := json.Marshal(state)
	if err != nil {
		return "", browserError(ctx, fmt.Errorf("keep_session: %w", err), browserStepFailedCode)
	}
	if len(text) > maxBrowserSessionBytes {
		message := fmt.Sprintf("keep_session: the cookies and the local storage have %d bytes, at most %d",
			len(text), maxBrowserSessionBytes)
		return "", spi.NewUserError(browserValuesTooLargeCode, message, nil)
	}
	redact.LearnDocument(ctx, string(text))
	return string(text), nil
}

// hasUnmaskedSession reports a session with a token that the run does not mask by value.
func (n *BrowserNode) hasUnmaskedSession(ctx context.Context) bool {
	return (n.Data.KeepSession || n.Data.Session != "") && redact.Sealed(ctx, n.GetID())
}

// learnSession masks each secret of a session by itself too: a page or an answer can show one. It
// returns false when there are more than the run can mask by value.
func learnSession(ctx context.Context, state *saltimbanque.StorageState) bool {
	found := sessionSecrets{}
	for _, cookie := range state.Cookies {
		shortest := minBrowserSessionSecret
		if cookie.HTTPOnly {
			shortest = minBrowserHTTPOnlySecret
		}
		found.addText(cookie.Value, shortest)
		if decoded, err := url.QueryUnescape(cookie.Value); err == nil && decoded != cookie.Value {
			found.addText(decoded, shortest)
		}
	}
	for _, origin := range state.Origins {
		for _, entry := range origin.LocalStorage {
			found.addText(entry.Value, minBrowserSessionSecret)
		}
	}
	complete := len(found) <= redact.MaxLearnedValues
	for text := range found {
		if len(text) > maxBrowserCoveredSecret {
			redact.LearnDocument(ctx, text)
			delete(found, text)
		}
	}
	secrets := make([]string, 0, len(found))
	for text := range found {
		if len(secrets) == redact.MaxLearnedValues {
			break
		}
		secrets = append(secrets, text)
	}
	redact.LearnSecret(ctx, secrets...)
	return complete
}

// sessionSecrets are the words of a session that can be a token.
type sessionSecrets map[string]struct{}

// addText adds a value of the session, and what it holds when it is JSON.
func (s sessionSecrets) addText(text string, shortest int) {
	var value any
	if strings.ContainsAny(text, "{[\"") && json.Unmarshal([]byte(text), &value) == nil {
		s.addJSON(value, shortest)
		return
	}
	// A token can stand behind a word, as in "Bearer eyJ…". Words of a sentence are short.
	for _, word := range strings.FieldsSeq(text) {
		if len(word) >= shortest && !isPageAddress(word) {
			s[word] = struct{}{}
		}
	}
}

func (s sessionSecrets) addJSON(value any, shortest int) {
	switch value := value.(type) {
	case string:
		s.addText(value, shortest)
	case []any:
		for _, item := range value {
			s.addJSON(item, shortest)
		}
	case map[string]any:
		for _, item := range value {
			s.addJSON(item, shortest)
		}
	}
}

// isPageAddress reports an address that carries nothing but a place, such as where a person
// goes after the sign-in. To mask it would hide the addresses in the report.
func isPageAddress(text string) bool {
	address, err := url.Parse(text)
	return err == nil && (address.Scheme == "http" || address.Scheme == "https") &&
		address.User == nil && address.RawQuery == "" && address.Fragment == ""
}
