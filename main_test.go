package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsGlobalFlagsBeforeCommand(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	opts, err := parseArgs([]string{"-f", "foo.yml", "--profile", "dev", "run", "db", "bash"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if opts.File != "foo.yml" {
		t.Fatalf("file = %q, want foo.yml", opts.File)
	}
	if !reflect.DeepEqual(opts.Profiles, []string{"dev"}) {
		t.Fatalf("profiles = %v, want [dev]", opts.Profiles)
	}
	if opts.Command != "run" {
		t.Fatalf("command = %q, want run", opts.Command)
	}
	if !reflect.DeepEqual(opts.Args, []string{"db", "bash"}) {
		t.Fatalf("args = %v, want [db bash]", opts.Args)
	}
}

func TestParseArgsEqualsSyntax(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	opts, err := parseArgs([]string{"--file=foo.yml", "--profile=dev", "status"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if opts.File != "foo.yml" || !reflect.DeepEqual(opts.Profiles, []string{"dev"}) || opts.Command != "status" {
		t.Fatalf("unexpected parse: %+v", opts)
	}
}

func TestParseArgsProfilesFromEnv(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "a, b ,,c")
	opts, err := parseArgs([]string{"status"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if !reflect.DeepEqual(opts.Profiles, []string{"a", "b", "c"}) {
		t.Fatalf("profiles = %v, want [a b c]", opts.Profiles)
	}
}

func TestParseArgsUnknownOption(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	if _, err := parseArgs([]string{"--nope", "status"}); err == nil {
		t.Fatal("expected error for unknown option")
	}
}

func writeCompose(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunStatusWithGlobalFlags verifies that global flags before the command
// are parsed correctly (the old code read os.Args directly).
func TestRunStatusWithGlobalFlags(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "system" {
			return []byte(`{"status":"running"}`), nil
		}
		return nil, ErrContainerNotFound
	}}

	code := run([]string{"-f", path, "status"}, r)
	if code != 1 {
		t.Fatalf("status exit = %d, want 1 for a not-created service", code)
	}

	found := false
	for _, call := range r.outputCalls {
		if len(call) >= 2 && call[0] == "inspect" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected an inspect call for the service")
	}
}

// TestRunOneOffWithGlobalFlags ensures `run <service>` resolves the right
// service even when -f precedes the command.
func TestRunOneOffWithGlobalFlags(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return []byte(`{"status":"running"}`), nil
	}}

	code := run([]string{"-f", path, "run", "web", "echo", "hi"}, r)
	if code != 0 {
		t.Fatalf("run exit = %d, want 0", code)
	}
	if len(r.runCalls) != 1 {
		t.Fatalf("expected 1 run call, got %d: %v", len(r.runCalls), r.runCalls)
	}
	args := r.runCalls[0]
	if !hasSubsequence(args, []string{"nginx:1", "echo", "hi"}) {
		t.Fatalf("run args %v missing image/command", args)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "web-run-") {
		t.Fatalf("expected a distinct one-off container name, got %v", args)
	}
}
