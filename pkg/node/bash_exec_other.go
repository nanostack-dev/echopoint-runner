//go:build !(linux || darwin)

package node

import (
	"context"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// runBash refuses to run: the bash node kills a command's whole process group,
// which this build does not implement on this platform.
func runBash(context.Context, bashRun) (bashOutcome, error) {
	return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "bash steps run only on Linux and macOS runners", nil)
}
