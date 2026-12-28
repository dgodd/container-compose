package main

import (
	"bytes"
	"errors"
	"io"
	"reflect"
	"strings"
	"sync"
	"testing"
)

const twoServiceCompose = `services:
  db:
    image: postgres:16
    stop_grace_period: 5s
  web:
    image: nginx:1
    platform: linux/amd64
    depends_on: [db]
`

func inspectState(state string) func(args []string) ([]byte, error) {
	return func(args []string) ([]byte, error) {
		if args[0] == "inspect" {
			return []byte(`[{"status":{"state":"` + state + `"}}]`), nil
		}
		return []byte(`[]`), nil
	}
}

func TestStopReverseDependencyOrder(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "-p", "p", "stop"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	want := [][]string{{"stop", "p-web"}, {"stop", "--time", "5", "p-db"}}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestStopReportsFailures(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	r.runFn = func(args []string) error {
		if args[len(args)-1] == "p-web" {
			return errors.New("boom")
		}
		return nil
	}
	if code := run([]string{"-f", path, "-p", "p", "stop"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	// A failure on one service does not prevent stopping the others.
	if len(r.runCalls) != 2 {
		t.Fatalf("calls = %v", r.runCalls)
	}
}

func TestStopHonorsInterrupt(t *testing.T) {
	stubInterrupted(t, true)
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "stop"}, r); code != exitInterrupted {
		t.Fatalf("exit = %d, want %d", code, exitInterrupted)
	}
	if len(r.runCalls) != 0 {
		t.Fatalf("expected no stop calls after interrupt, got %v", r.runCalls)
	}
}

func TestRestart(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(inspectState("running"))
	if code := run([]string{"-f", path, "-p", "p", "restart", "web"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	// Named services include their dependencies, in dependency order.
	want := [][]string{
		{"stop", "--time", "5", "p-db"}, {"start", "p-db"},
		{"stop", "p-web"}, {"start", "p-web"},
	}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestRmRefusesRunningWithoutForce(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(inspectState("running"))
	if code := run([]string{"-f", path, "rm", "web"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if len(r.runCalls) != 0 {
		t.Fatalf("expected no calls, got %v", r.runCalls)
	}
}

func TestRmForce(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(inspectState("running"))
	if code := run([]string{"-f", path, "-p", "p", "rm", "-f", "web"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	want := [][]string{{"stop", "p-web"}, {"delete", "p-web"}}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestRmSkipsMissingContainers(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "rm"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if len(r.runCalls) != 0 {
		t.Fatalf("expected no calls, got %v", r.runCalls)
	}
}

func TestPull(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "pull"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	want := [][]string{
		{"image", "pull", "postgres:16"},
		{"image", "pull", "--platform", "linux/amd64", "nginx:1"},
	}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestExecCommand(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "-p", "p", "exec", "web", "ls", "-la"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if len(r.runCalls) != 1 || !hasSubsequence(r.runCalls[0], []string{"p-web", "ls", "-la"}) {
		t.Fatalf("calls = %v", r.runCalls)
	}

	r.runFn = func([]string) error { return errors.New("exit status 2") }
	if code := run([]string{"-f", path, "exec", "web", "false"}, r); code != exitFailure {
		t.Fatalf("failed exec exit = %d, want %d", code, exitFailure)
	}
}

func TestLogsSingleService(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "-p", "p", "logs", "--tail=10", "-f", "web"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	want := [][]string{{"logs", "-f", "-n", "10", "p-web"}}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestLogsMultipleServicesArePrefixed(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	r.runIOFn = func(args []string, stdout, stderr io.Writer) error {
		if stdout == nil || stderr == nil {
			t.Error("expected prefixing writers for multiple services")
		}
		return nil
	}
	for _, follow := range []bool{false, true} {
		r.runIOCalls = nil
		args := []string{"-f", path, "-p", "p", "logs"}
		if follow {
			args = append(args, "-f")
		}
		if code := run(args, r); code != exitOK {
			t.Fatalf("follow=%v exit = %d", follow, code)
		}
		if len(r.runIOCalls) != 2 {
			t.Fatalf("follow=%v calls = %v", follow, r.runIOCalls)
		}
	}
}

func TestPrefixWriter(t *testing.T) {
	var out bytes.Buffer
	w := &prefixWriter{prefix: "db  | ", w: &out, mu: &sync.Mutex{}}
	io.WriteString(w, "one\ntw")
	io.WriteString(w, "o\nthree")
	w.Flush()
	want := "db  | one\ndb  | two\ndb  | three\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestLoginDeduplicatesRegistries(t *testing.T) {
	path := writeCompose(t, `services:
  a:
    image: registry.example.com/a:1
  b:
    image: registry.example.com/b:1
  c:
    image: nginx:1
`)
	original := loginFunc
	t.Cleanup(func() { loginFunc = original })
	var hosts []string
	loginFunc = func(_ Runner, host string) error {
		hosts = append(hosts, host)
		return nil
	}
	if code := run([]string{"-f", path, "login"}, runtimeRunner(nil)); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if want := []string{"registry.example.com"}; !reflect.DeepEqual(hosts, want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}

	loginFunc = func(Runner, string) error { return errors.New("denied") }
	if code := run([]string{"-f", path, "login"}, runtimeRunner(nil)); code != exitFailure {
		t.Fatalf("failed login exit = %d, want %d", code, exitFailure)
	}
}

func TestUpAttachedStopsServicesOnInterrupt(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	var mu sync.Mutex
	stopped := false
	original := interrupted
	t.Cleanup(func() { interrupted = original })
	interrupted = func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stopped
	}

	r := runtimeRunner(nil)
	r.runFn = func(args []string) error {
		if args[0] == "logs" {
			// Simulate Ctrl-C ending the log stream.
			mu.Lock()
			stopped = true
			mu.Unlock()
		}
		return nil
	}
	code := run([]string{"-f", path, "-p", "p", "up"}, r)
	if code != exitInterrupted {
		t.Fatalf("exit = %d, want %d", code, exitInterrupted)
	}
	if len(r.runStderrCalls) != 1 || r.runStderrCalls[0][0] != "run" {
		t.Fatalf("expected the container to be created, got %v", r.runStderrCalls)
	}
	// image pull, then logs -f, then stop after the interrupt.
	if got := verbs(r.runCalls); !reflect.DeepEqual(got, []string{"image", "logs", "stop"}) {
		t.Fatalf("calls = %v", r.runCalls)
	}
}

func TestUpAttachedReturnsWhenLogsEnd(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := runtimeRunner(inspectState("running"))
	if code := run([]string{"-f", path, "-p", "p", "up"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	want := [][]string{{"logs", "-f", "p-web"}}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runCalls, want)
	}
}

func TestUpSkipsDependentsOfFailedServices(t *testing.T) {
	path := writeCompose(t, twoServiceCompose)
	r := runtimeRunner(nil)
	r.runStderrFn = func(args []string) (string, error) {
		if hasSubsequence(args, []string{"--name", "p-db"}) {
			return "boom", errors.New("exit status 1")
		}
		return "", nil
	}
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	for _, call := range r.runStderrCalls {
		if strings.Contains(strings.Join(call, " "), "p-web") {
			t.Fatalf("web should not start when db failed: %v", r.runStderrCalls)
		}
	}
}
