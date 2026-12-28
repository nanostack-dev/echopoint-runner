package jobrunner

import "github.com/nanostack-dev/echopoint-runner/internal/controlplane"

// Capabilities lists what this runner build supports. A caller that claims a
// job itself, such as the CLI's ephemeral run, declares them on its claim so
// the control plane can refuse a job this build cannot run safely.
func Capabilities() []string {
	return controlplane.Capabilities()
}

// CapabilityBashNode is the capability a caller adds to its claim when it set
// Config.BashEnabled. Capabilities never lists it: it is the operator's
// opt-in, not a property of the build.
const CapabilityBashNode = controlplane.CapabilityBashNode

// CapabilityBrowserNode is the capability a caller adds to its claim when it set
// Config.Browsers. Like CapabilityBashNode it is the operator's opt-in.
const CapabilityBrowserNode = controlplane.CapabilityBrowserNode

// CapabilityBrowserPageSettings goes with CapabilityBrowserNode: this build
// applies the page settings of a browser node.
const CapabilityBrowserPageSettings = controlplane.CapabilityBrowserPageSettings

// CapabilityBrowserVideo goes with CapabilityBrowserNode too: this build records the
// video of a browser node and uploads it with the token of the Job.
const CapabilityBrowserVideo = controlplane.CapabilityBrowserVideo

// CapabilityBrowserPageErrors goes with CapabilityBrowserNode too: this build applies
// fail_on_page_errors of a browser node.
const CapabilityBrowserPageErrors = controlplane.CapabilityBrowserPageErrors

// CapabilityBrowserSession goes with CapabilityBrowserNode too: this build applies
// keep_session and session of a browser node.
const CapabilityBrowserSession = controlplane.CapabilityBrowserSession
