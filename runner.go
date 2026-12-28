package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ErrContainerNotFound indicates that the requested container does not exist.
var ErrContainerNotFound = errors.New("container not found")

// CommandError wraps a failed `container` invocation and preserves stderr so
// callers can surface a useful message instead of a bare exit status.
type CommandError struct {
	Args   []string
	Stderr string
	Err    error
}

func (e *CommandError) Error() string {
	if e.Stderr != "" {
		return fmt.Sprintf("container %s: %s", strings.Join(e.Args, " "), strings.TrimSpace(e.Stderr))
	}
	return fmt.Sprintf("container %s: %v", strings.Join(e.Args, " "), e.Err)
}

func (e *CommandError) Unwrap() error { return e.Err }

// Runner abstracts invoking the `container` binary so command logic can be
// exercised with a fake in tests.
type Runner interface {
	// Run invokes container with args, streaming stdin/stdout/stderr.
	Run(args ...string) error
	// Output invokes container with args, capturing stdout. Stderr is captured
	// and exposed through the returned error.
	Output(args ...string) ([]byte, error)
	// OutputTimeout is Output with a deadline: the command is killed, and an
	// error returned, if it runs longer than timeout.
	OutputTimeout(timeout time.Duration, args ...string) ([]byte, error)
	// RunCaptureStderr invokes container with args, streaming stdin/stdout
	// while teeing stderr to the process, and returns the captured stderr.
	RunCaptureStderr(args ...string) (string, error)
	// RunIO invokes container with args using the given streams. A nil stdin
	// provides no input; nil stdout/stderr discard output.
	RunIO(stdin io.Reader, stdout, stderr io.Writer, args ...string) error
}

type execRunner struct{}

func (execRunner) Run(args ...string) error {
	cmd := exec.Command("container", args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return runTracked(cmd)
}

func (execRunner) RunCaptureStderr(args ...string) (string, error) {
	cmd := exec.Command("container", args...)
	var stderr bytes.Buffer
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = io.MultiWriter(os.Stderr, &stderr)
	err := runTracked(cmd)
	return stderr.String(), err
}

func (execRunner) RunIO(stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	cmd := exec.Command("container", args...)
	cmd.Stdin = stdin
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	return runTracked(cmd)
}

func (execRunner) Output(args ...string) ([]byte, error) {
	return captureOutput(exec.Command("container", args...), args)
}

func (execRunner) OutputTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "container", args...)
	// Don't wait on output pipes held open by anything the command started.
	cmd.WaitDelay = time.Second
	out, err := captureOutput(cmd, args)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("container %s: timed out after %s", strings.Join(args, " "), timeout)
	}
	return out, err
}

func captureOutput(cmd *exec.Cmd, args []string) ([]byte, error) {
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := runTracked(cmd); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if isNotFoundMessage(msg) {
			return nil, fmt.Errorf("%w: %s", ErrContainerNotFound, notFoundName(msg))
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return nil, &CommandError{Args: args, Stderr: msg, Err: err}
		}
		return nil, err
	}
	return stdout.Bytes(), nil
}

// children tracks running child processes so termination signals can be
// forwarded to them.
var children = struct {
	sync.Mutex
	procs map[*os.Process]struct{}
}{procs: map[*os.Process]struct{}{}}

func runTracked(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	children.Lock()
	children.procs[cmd.Process] = struct{}{}
	children.Unlock()
	err := cmd.Wait()
	children.Lock()
	delete(children.procs, cmd.Process)
	children.Unlock()
	return err
}

func signalChildren(sig os.Signal) {
	children.Lock()
	defer children.Unlock()
	for proc := range children.procs {
		_ = proc.Signal(sig)
	}
}

// isNotFoundMessage reports whether stderr from the container CLI indicates a
// missing container. The CLI prints e.g. "Error: container not found: <name>".
func isNotFoundMessage(stderr string) bool {
	return strings.Contains(strings.ToLower(stderr), "container not found")
}

func notFoundName(stderr string) string {
	lower := strings.ToLower(stderr)
	if idx := strings.LastIndex(lower, "container not found:"); idx >= 0 {
		return strings.TrimSpace(stderr[idx+len("container not found:"):])
	}
	return ""
}

// ensureRuntime verifies that the container system is reachable through the
// runner, returning an actionable error when the binary is missing or the
// system services are not running.
func ensureRuntime(r Runner) error {
	out, err := r.Output("system", "status", "--format", "json")
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("the `container` binary was not found on $PATH; install Apple's container runtime first: %w", err)
		}
		return fmt.Errorf("unable to query the container system (try `container system start`): %w", err)
	}
	var status struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(out, &status); err != nil {
		return fmt.Errorf("unable to parse container system status: %w", err)
	}
	if status.Status != "running" {
		return fmt.Errorf("container system is not running (status %q); run `container system start`", status.Status)
	}
	return nil
}
