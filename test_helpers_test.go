package main

import (
	"errors"
	"io"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"
)

// TestMain keeps the unit tests offline: the post-command version check would
// otherwise call the GitHub releases API.
func TestMain(m *testing.M) {
	versionCheck = func(Runner) string { return "" }
	sleep = func(time.Duration) {}
	os.Exit(m.Run())
}

// fakeRunner is a Runner implementation for tests. outputFn/runFn let each
// test decide how to respond to a given argument list. It is safe for
// concurrent use (logs -f runs services in parallel).
type fakeRunner struct {
	mu             sync.Mutex
	runCalls       [][]string
	outputCalls    [][]string
	runStderrCalls [][]string
	runIOCalls     [][]string
	runIOStdin     []string
	timeouts       []time.Duration
	runFn          func(args []string) error
	outputFn       func(args []string) ([]byte, error)
	runStderrFn    func(args []string) (string, error)
	// runIOFn may write to stdout/stderr (either may be nil).
	runIOFn func(args []string, stdout, stderr io.Writer) error
}

func (f *fakeRunner) record(calls *[][]string, args []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	*calls = append(*calls, append([]string(nil), args...))
}

func (f *fakeRunner) Run(args ...string) error {
	f.record(&f.runCalls, args)
	if f.runFn != nil {
		return f.runFn(args)
	}
	return nil
}

func (f *fakeRunner) Output(args ...string) ([]byte, error) {
	f.record(&f.outputCalls, args)
	if f.outputFn != nil {
		return f.outputFn(args)
	}
	return nil, nil
}

func (f *fakeRunner) OutputTimeout(timeout time.Duration, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.timeouts = append(f.timeouts, timeout)
	f.mu.Unlock()
	return f.Output(args...)
}

func (f *fakeRunner) RunCaptureStderr(args ...string) (string, error) {
	f.record(&f.runStderrCalls, args)
	if f.runStderrFn != nil {
		return f.runStderrFn(args)
	}
	return "", nil
}

func (f *fakeRunner) RunIO(stdin io.Reader, stdout, stderr io.Writer, args ...string) error {
	f.record(&f.runIOCalls, args)
	input := ""
	if stdin != nil {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		input = string(b)
	}
	f.mu.Lock()
	f.runIOStdin = append(f.runIOStdin, input)
	f.mu.Unlock()
	if f.runIOFn != nil {
		return f.runIOFn(args, stdout, stderr)
	}
	return nil
}

// runtimeRunner returns a fakeRunner whose `system status` reports a running
// runtime and whose other Output calls are answered by fn (nil: not found).
func runtimeRunner(fn func(args []string) ([]byte, error)) *fakeRunner {
	return &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "system" {
			return []byte(`{"status":"running"}`), nil
		}
		if fn != nil {
			return fn(args)
		}
		return nil, ErrContainerNotFound
	}}
}

// commands returns the first argument of each call.
func verbs(calls [][]string) []string {
	out := make([]string, len(calls))
	for i, c := range calls {
		if len(c) > 0 {
			out[i] = c[0]
		}
	}
	return out
}

// deps builds a short-form DependsOn.
func deps(names ...string) DependsOn {
	d := make(DependsOn, len(names))
	for i, n := range names {
		d[i] = Dependency{Service: n, Condition: conditionStarted}
	}
	return d
}

// shortVolumes parses short-syntax volume specs, panicking on error.
func shortVolumes(specs ...string) VolumeList {
	var out VolumeList
	for _, spec := range specs {
		v, err := parseVolumeSpec(spec)
		if err != nil {
			panic(err)
		}
		out = append(out, v)
	}
	return out
}

// stubInterrupted makes interrupted() report value for the test's duration.
func stubInterrupted(t *testing.T, value bool) {
	t.Helper()
	original := interrupted
	interrupted = func() bool { return value }
	t.Cleanup(func() { interrupted = original })
}

// argListsEqual compares captured argument lists.
func argListsEqual(got [][]string, want [][]string) bool {
	return reflect.DeepEqual(got, want)
}

// hasSubsequence reports whether want appears as a contiguous run inside got.
func hasSubsequence(got, want []string) bool {
	if len(want) == 0 {
		return true
	}
	for i := 0; i+len(want) <= len(got); i++ {
		match := true
		for j := range want {
			if got[i+j] != want[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// errNotFound is a convenient not-found error for fake outputs.
func errNotFound() error {
	return errors.New("container not found")
}
