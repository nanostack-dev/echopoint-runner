package node

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/nanostack-dev/saltimbanque/steps"

	"github.com/nanostack-dev/echopoint-runner/pkg/redact"
)

const (
	// maxBrowserMocks counts those of the node and those of its steps. Each one keeps its
	// content in memory until the end of the node.
	maxBrowserMocks = 50
	// These two bound the texts of one mock, and those of the page settings and all mocks,
	// once the names in them have values. saltimbanque has such a limit for each step only,
	// and a name of a few bytes can stand for a megabyte, thousands of times. A page can ask
	// for a mock 20,000 times at once, and the runner then holds as many copies.
	maxBrowserMockText   = 256 << 10
	maxBrowserFilledText = 4 << 20
)

// browserPermissions are those that stay inside the browser. The others give a page
// something of the runner's machine: its camera, microphone, MIDI devices, sensors, fonts
// or network.
//
//nolint:gochecknoglobals // immutable lookup table
var browserPermissions = []string{
	"background-sync", "clipboard-read", "clipboard-write", "geolocation", "notifications", "payment-handler",
	"screen-wake-lock", "storage-access",
}

// BrowserData is a list of steps in a browser, in the format of saltimbanque
// (https://github.com/nanostack-dev/saltimbanque/blob/main/docs/steps.md). Every field but
// Files, KeepDownloads, KeepSession and Session has the name and the form of a key of a step file. Left out are name (the node has
// a display name), inputs (the flow declares them) and browser (there is only Chromium).
type BrowserData struct {
	BaseURL         string                 `json:"base_url,omitempty"`
	Device          string                 `json:"device,omitempty"`
	Viewport        *steps.Viewport        `json:"viewport,omitempty"`
	Locale          string                 `json:"locale,omitempty"`
	Timezone        string                 `json:"timezone,omitempty"`
	ColorScheme     string                 `json:"color_scheme,omitempty"`
	Geolocation     *steps.Geolocation     `json:"geolocation,omitempty"`
	Permissions     []string               `json:"permissions,omitempty"`
	Clock           string                 `json:"clock,omitempty"`
	HTTPCredentials *steps.HTTPCredentials `json:"http_credentials,omitempty"`
	Mocks           []steps.Mock           `json:"mocks,omitempty"`
	Overlays        []steps.Overlay        `json:"overlays,omitempty"`
	Steps           []steps.Step           `json:"steps"`
	Video           *steps.Video           `json:"video,omitempty"`
	// FailOnPageErrors is true or its settings in a flow. Nil ignores the errors of pages.
	FailOnPageErrors *steps.FailOnPageErrors `json:"fail_on_page_errors,omitempty"`

	Files map[string]BrowserFile `json:"files,omitempty"`
	// KeepDownloads says which of the files that the pages download stay with the run:
	// without_secrets (the default), all or none.
	KeepDownloads string `json:"keep_downloads,omitempty"`
	// KeepSession publishes the secret output session: the cookies and the local storage that
	// the browser has after the last step.
	KeepSession bool `json:"keep_session,omitempty"`
	// Session is a reference to that output of another node. The browser starts with it, so
	// the person is still signed in.
	Session   string `json:"session,omitempty"`
	TimeoutMs int    `json:"timeout_ms,omitempty"`
}

// UnmarshalJSON reads the settings that are objects or lists with the reader of
// saltimbanque. It refuses a key that does not exist and names the place of a mistake,
// where encoding/json ignores the one and leaves out the other.
func (d *BrowserData) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// saltimbanque knows false only as the value of a key, not as settings.
	known := len(fields)
	maps.DeleteFunc(fields, func(name string, value json.RawMessage) bool {
		return (name == "video" || name == "fail_on_page_errors") && string(value) == "false"
	})
	if len(fields) < known {
		var err error
		if data, err = json.Marshal(fields); err != nil {
			return err
		}
	}
	maps.DeleteFunc(fields, func(name string, value json.RawMessage) bool {
		return string(value) == "null" || string(value) == "[]" ||
			!slices.Contains(
				[]string{
					"geolocation", "permissions", "http_credentials", "mocks", "overlays", "video",
					"fail_on_page_errors",
				},
				name,
			)
	})
	if len(fields) > 0 {
		strict, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		if err = json.Unmarshal(strict, new(steps.Script)); err != nil {
			return err
		}
	}
	type plain BrowserData
	return json.Unmarshal(data, (*plain)(d))
}

// Script is the step file that the node runs.
func (d BrowserData) Script() *steps.Script {
	return &steps.Script{
		BaseURL: d.BaseURL, Device: d.Device, Viewport: d.Viewport, Locale: d.Locale, Timezone: d.Timezone,
		ColorScheme: d.ColorScheme, Geolocation: d.Geolocation, Permissions: d.Permissions, Clock: d.Clock,
		HTTPCredentials: d.HTTPCredentials, Mocks: d.Mocks, Overlays: d.Overlays, Video: d.Video,
		FailOnPageErrors: d.FailOnPageErrors, TimeoutMS: d.TimeoutMs, Steps: d.Steps,
	}
}

// mocks are those of the node and those that its steps add.
func (d BrowserData) mocks() []steps.Mock {
	all := slices.Clone(d.Mocks)
	for i := range d.Steps {
		if d.Steps[i].Mock != nil {
			all = append(all, *d.Steps[i].Mock)
		}
	}
	return all
}

// validateSettings checks what the runner limits further than saltimbanque does.
func (d BrowserData) validateSettings() error {
	if n := len(d.mocks()); n > maxBrowserMocks {
		return fmt.Errorf("%d mocks, at most %d with those of the steps", n, maxBrowserMocks)
	}
	for _, name := range d.Permissions {
		if !slices.Contains(browserPermissions, name) {
			return fmt.Errorf("permission %q is not one of %s", name, strings.Join(browserPermissions, ", "))
		}
	}
	if d.KeepDownloads != "" && !slices.Contains(keepDownloadsValues, d.KeepDownloads) {
		return fmt.Errorf(
			"keep_downloads %q is not one of %s",
			d.KeepDownloads,
			strings.Join(keepDownloadsValues, ", "),
		)
	}
	// The message does not repeat it: it can be a real session.
	if d.Session != "" && !browserSessionReference.MatchString(d.Session) {
		return errors.New("session must be one reference, such as {{sign-in.session}}")
	}
	// Without a position of the flow, the browser would look for the real one.
	if slices.Contains(d.Permissions, "geolocation") && d.Geolocation == nil {
		return errors.New("the permission geolocation needs the position: write geolocation with latitude and " +
			"longitude, which also grants it")
	}
	return nil
}

var browserReference = regexp.MustCompile(`\{\{\s*([^{}\n]+?)\s*\}\}`)

// fill replaces each {{name}} of a text as saltimbanque does.
func (v *browserValues) fill(text string) (string, error) {
	var failed error
	filled := browserReference.ReplaceAllStringFunc(text, func(reference string) string {
		value, _, err := v.resolve(browserReference.FindStringSubmatch(reference)[1])
		failed = errors.Join(failed, err)
		return value
	})
	return filled, failed
}

// checkFilledText fails when the values of the flow make a mock, or the page settings and
// the mocks together, too large. Values that a step saves are not known yet, and count for
// nothing.
func (v *browserValues) checkFilledText(data BrowserData) error {
	total, err := v.filledSize([]any{
		data.BaseURL, data.HTTPCredentials, data.Overlays, data.FailOnPageErrors,
	}, false)
	if err != nil {
		return err
	}
	for _, mock := range data.mocks() {
		content := mock.JSON
		mock.JSON = nil
		size, sizeErr := v.filledSize(mock, false)
		if sizeErr != nil {
			return sizeErr
		}
		contentSize, sizeErr := v.filledSize(content, true)
		if sizeErr != nil {
			return sizeErr
		}
		if size += contentSize; size > maxBrowserMockText {
			return fmt.Errorf("the mock %s is larger than 256 KiB once the names in it have values", mock.String())
		}
		total += size
	}
	if total > maxBrowserFilledText {
		return errors.New("base_url, http_credentials, overlays, fail_on_page_errors and the mocks are larger " +
			"than 4 MiB together once the names in them have values")
	}
	return nil
}

// filledSize is the size of a value as JSON, with the values of the names in its texts. In
// the JSON of a mock a value is written as JSON too, where a quote takes two bytes and a
// control character six. It stops counting above the largest limit.
func (v *browserValues) filledSize(value any, asJSON bool) (int, error) {
	encoded, err := plainJSON(value)
	if err != nil {
		return 0, err
	}
	var tree any
	if err = json.Unmarshal(encoded, &tree); err != nil {
		return 0, err
	}
	size := len(encoded)
	sizes := map[string]int{}
	for _, text := range leafStrings(tree, nil) {
		for _, reference := range browserReference.FindAllStringSubmatch(text, -1) {
			name := reference[1]
			if strings.HasPrefix(name, "steps.") {
				continue
			}
			if _, known := sizes[name]; !known {
				if sizes[name], err = v.valueSize(name, asJSON); err != nil {
					return 0, err
				}
			}
			if size += sizes[name]; size > maxBrowserFilledText {
				return size, nil
			}
		}
	}
	return size, nil
}

func (v *browserValues) valueSize(name string, asJSON bool) (int, error) {
	text, _, err := v.resolve(name)
	if err != nil || !asJSON {
		return len(text), err
	}
	encoded, err := plainJSON(text)
	return len(encoded) - len(`""`), err
}

// plainJSON writes HTML as it is. json.Marshal takes six bytes for each <, > and &.
func plainJSON(value any) ([]byte, error) {
	var encoded bytes.Buffer
	encoder := json.NewEncoder(&encoded)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(value)
	return bytes.TrimSuffix(encoded.Bytes(), []byte("\n")), err
}

func leafStrings(value any, into []string) []string {
	switch typed := value.(type) {
	case string:
		return append(into, typed)
	case []any:
		for _, item := range typed {
			into = leafStrings(item, into)
		}
	case map[string]any:
		for _, item := range typed {
			into = leafStrings(item, into)
		}
	}
	return into
}

// learnLogin makes the password of http_credentials a secret of the run, also when the
// flow does not say that it is one, and so is the header that holds it, which a page can
// show back. A name without a value fails the node later, and leaves nothing to hide.
func (v *browserValues) learnLogin(login *steps.HTTPCredentials) {
	if login == nil {
		return
	}
	password, err := v.fill(login.Password)
	if err != nil || password == "" {
		return
	}
	redact.LearnSecret(v.ctx.Context(), password)
	if username, usernameErr := v.fill(login.Username); usernameErr == nil {
		redact.LearnSecret(v.ctx.Context(), base64.StdEncoding.EncodeToString([]byte(username+":"+password)))
	}
}
