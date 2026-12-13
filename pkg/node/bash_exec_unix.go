//go:build linux || darwin

package node

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/nanostack-dev/echopoint-runner/pkg/spi"
)

// bashDrainTimeout bounds the wait for stdout and stderr to close after bash
// exited and its process group was killed. A process that left the group
// (setsid) can still hold a pipe; its output is then cut there.
const bashDrainTimeout = 2 * time.Second

// runBash runs `bash -c command` once in its own process group, in a fresh
// temporary directory, with only PATH, HOME, LANG and the node's env. When bash
// exits, times out or the run is cancelled, the whole group is killed, so a
// background child does not outlive the step.
func runBash(parent context.Context, run bashRun) (bashOutcome, error) {
	path, err := exec.LookPath("bash")
	if err != nil {
		return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "bash was not found on the runner's PATH", nil)
	}
	dir, err := os.MkdirTemp("", "echopoint-bash-")
	if err != nil {
		return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "could not create the working directory", nil)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "could not open the stdout pipe", nil)
	}
	defer func() { _ = stdoutR.Close() }()
	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		_ = stdoutW.Close()
		return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "could not open the stderr pipe", nil)
	}
	defer func() { _ = stderrR.Close() }()

	ctx, cancel := context.WithTimeout(parent, run.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "-c", run.command)
	cmd.Dir = dir
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LANG=C.UTF-8"}, run.env...)
	cmd.Stdout = stdoutW
	cmd.Stderr = stderrW
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return killProcessGroup(cmd.Process.Pid) }

	startedAt := time.Now()
	startErr := cmd.Start()
	// The child holds its own copies; the runner keeps only the read ends, so
	// the reads end when the last writer in the group exits.
	_ = stdoutW.Close()
	_ = stderrW.Close()
	if startErr != nil {
		return bashOutcome{}, spi.NewUserError(bashStartFailedCode, "could not start bash: "+startErr.Error(), nil)
	}

	stdout := &bashCapture{limit: maxBashStreamBytes + bashStreamMaskMargin}
	stderr := &bashCapture{limit: maxBashStreamBytes + bashStreamMaskMargin}
	var readers sync.WaitGroup
	readers.Go(func() { _, _ = io.Copy(stdout, stdoutR) })
	readers.Go(func() { _, _ = io.Copy(stderr, stderrR) })

	_ = cmd.Wait()
	duration := time.Since(startedAt)
	_ = killProcessGroup(cmd.Process.Pid)
	drainBashPipes(&readers, stdoutR, stderrR)

	outcome := bashOutcome{
		exitCode:        cmd.ProcessState.ExitCode(),
		stdout:          string(stdout.buf),
		stderr:          string(stderr.buf),
		stdoutTruncated: stdout.overflowed,
		stderrTruncated: stderr.overflowed,
		duration:        duration,
	}
	if ctx.Err() != nil && !cmd.ProcessState.Success() {
		if parent.Err() != nil {
			outcome.cancelled = true
		} else {
			outcome.timedOut = true
		}
	}
	return outcome, nil
}

// killProcessGroup sends SIGKILL to every process of the group pid leads. A
// group that is already gone is not an error.
func killProcessGroup(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}

// drainBashPipes waits for both readers, and closes the pipes after
// bashDrainTimeout to end reads a process outside the group keeps open.
func drainBashPipes(readers *sync.WaitGroup, pipes ...*os.File) {
	done := make(chan struct{})
	go func() {
		readers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(bashDrainTimeout):
		for _, pipe := range pipes {
			_ = pipe.Close()
		}
		<-done
	}
}
