package main

import (
	"errors"
	"os"
	"reflect"
	"testing"
)

// TestMain keeps the unit tests offline: the post-command version check would
// otherwise call the GitHub releases API.
func TestMain(m *testing.M) {
	versionCheck = func(Runner) string { return "" }
	os.Exit(m.Run())
}

// fakeRunner is a Runner implementation for tests. outputFn/runFn let each
// test decide how to respond to a given argument list.
type fakeRunner struct {
	runCalls       [][]string
	outputCalls    [][]string
	runStderrCalls [][]string
	runFn          func(args []string) error
	outputFn       func(args []string) ([]byte, error)
	runStderrFn    func(args []string) (string, error)
}

func (f *fakeRunner) Run(args ...string) error {
	f.runCalls = append(f.runCalls, append([]string(nil), args...))
	if f.runFn != nil {
		return f.runFn(args)
	}
	return nil
}

func (f *fakeRunner) Output(args ...string) ([]byte, error) {
	f.outputCalls = append(f.outputCalls, append([]string(nil), args...))
	if f.outputFn != nil {
		return f.outputFn(args)
	}
	return nil, nil
}

func (f *fakeRunner) RunCaptureStderr(args ...string) (string, error) {
	f.runStderrCalls = append(f.runStderrCalls, append([]string(nil), args...))
	if f.runStderrFn != nil {
		return f.runStderrFn(args)
	}
	return "", nil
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
