package main

import (
	"bufio"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
)

func TestRegistryHost(t *testing.T) {
	cases := map[string]string{
		"nginx:1":            "",
		"library/nginx":      "",
		"ghcr.io/app:1":      "ghcr.io",
		"localhost/app":      "localhost",
		"localhost:5000/app": "localhost:5000",
		"123456789012.dkr.ecr.us-east-1.amazonaws.com/app:1": "123456789012.dkr.ecr.us-east-1.amazonaws.com",
		"app@sha256:abc": "",
	}
	for image, want := range cases {
		if got := registryHost(image); got != want {
			t.Errorf("registryHost(%q) = %q, want %q", image, got, want)
		}
	}
}

func TestIsAuthError(t *testing.T) {
	cases := []struct {
		output string
		want   bool
	}{
		{"Error: 401 Unauthorized", true},
		{"unauthorized", true},
		{"Access Denied", true},
		{"no credentials found for registry", true},
		{"image not found", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := isAuthError(tc.output); got != tc.want {
			t.Errorf("isAuthError(%q) = %v, want %v", tc.output, got, tc.want)
		}
	}
}

func TestRunContainerWithAuthRetry(t *testing.T) {
	original := loginFunc
	defer func() { loginFunc = original }()

	attempts := 0
	r := &fakeRunner{runStderrFn: func(args []string) (string, error) {
		attempts++
		if attempts == 1 {
			return "Error: 401 Unauthorized", errors.New("exit status 1")
		}
		return "", nil
	}}

	var loggedIn string
	loginFunc = func(_ Runner, host string) error {
		loggedIn = host
		return nil
	}

	if err := runContainerWithAuthRetry(r, []string{"run", "x"}, "registry.example.com/app:1"); err != nil {
		t.Fatalf("runContainerWithAuthRetry: %v", err)
	}
	if loggedIn != "registry.example.com" {
		t.Fatalf("logged in to %q, want registry.example.com", loggedIn)
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
}

func TestRunContainerWithAuthRetryLoginFails(t *testing.T) {
	original := loginFunc
	defer func() { loginFunc = original }()

	r := &fakeRunner{runStderrFn: func(args []string) (string, error) {
		return "Unauthorized", errors.New("exit status 1")
	}}
	loginFunc = func(_ Runner, host string) error { return errors.New("bad credentials") }

	if err := runContainerWithAuthRetry(r, []string{"run", "x"}, "registry.example.com/app:1"); err == nil {
		t.Fatal("expected an error when login fails")
	}
}

func TestRunContainerWithAuthRetryNonAuthError(t *testing.T) {
	r := &fakeRunner{runStderrFn: func(args []string) (string, error) {
		return "some other failure", errors.New("exit status 1")
	}}
	if err := runContainerWithAuthRetry(r, []string{"run", "x"}, "registry.example.com/app:1"); err == nil {
		t.Fatal("expected the original error to be returned")
	}
	if len(r.runStderrCalls) != 1 {
		t.Fatalf("expected no retry, got %d calls", len(r.runStderrCalls))
	}
}

// stubPrompts feeds input to the login prompts and reports stdin as not a
// terminal, restoring the originals when the test ends.
func stubPrompts(t *testing.T, input string) *strings.Builder {
	t.Helper()
	origIn, origOut, origPassword := promptIn, promptOut, readPassword
	t.Cleanup(func() { promptIn, promptOut, readPassword = origIn, origOut, origPassword })
	promptIn = bufio.NewReader(strings.NewReader(input))
	out := &strings.Builder{}
	promptOut = out
	readPassword = func() (string, error) { return "", errNotTerminal }
	return out
}

func TestLoginGenericUsesEnvironment(t *testing.T) {
	t.Setenv("CONTAINER_REGISTRY_USERNAME", "alice")
	t.Setenv("CONTAINER_REGISTRY_PASSWORD", "s3cret")
	stubPrompts(t, "")
	r := &fakeRunner{}
	if err := loginToRegistry(r, "registry.example.com"); err != nil {
		t.Fatalf("loginToRegistry: %v", err)
	}
	want := [][]string{{"registry", "login", "registry.example.com", "--username", "alice", "--password-stdin"}}
	if !reflect.DeepEqual(r.runIOCalls, want) {
		t.Fatalf("calls = %v, want %v", r.runIOCalls, want)
	}
	if r.runIOStdin[0] != "s3cret" {
		t.Fatalf("password sent on stdin = %q", r.runIOStdin[0])
	}
}

// Regression test: each prompt used to create its own bufio.Reader, so with
// piped input the first prompt swallowed the password line.
func TestLoginGenericPromptsShareInput(t *testing.T) {
	t.Setenv("CONTAINER_REGISTRY_USERNAME", "")
	t.Setenv("CONTAINER_REGISTRY_PASSWORD", "")
	out := stubPrompts(t, "bob\nhunter2\n")
	r := &fakeRunner{}
	if err := loginToRegistry(r, "registry.example.com"); err != nil {
		t.Fatalf("loginToRegistry: %v", err)
	}
	if !hasSubsequence(r.runIOCalls[0], []string{"--username", "bob"}) || r.runIOStdin[0] != "hunter2" {
		t.Fatalf("calls = %v stdin = %v", r.runIOCalls, r.runIOStdin)
	}
	if !strings.Contains(out.String(), "Username for registry.example.com") {
		t.Fatalf("prompt output = %q", out.String())
	}
}

func TestLoginGenericNoInput(t *testing.T) {
	t.Setenv("CONTAINER_REGISTRY_USERNAME", "")
	t.Setenv("CONTAINER_REGISTRY_PASSWORD", "")
	stubPrompts(t, "")
	r := &fakeRunner{}
	if err := loginToRegistry(r, "registry.example.com"); err == nil {
		t.Fatal("expected an error when stdin has no input")
	}
	if len(r.runIOCalls) != 0 {
		t.Fatalf("should not attempt a login, got %v", r.runIOCalls)
	}
}

func TestLoginReportsRuntimeError(t *testing.T) {
	t.Setenv("CONTAINER_REGISTRY_USERNAME", "alice")
	t.Setenv("CONTAINER_REGISTRY_PASSWORD", "wrong")
	stubPrompts(t, "")
	r := &fakeRunner{runIOFn: func(args []string, stdout, stderr io.Writer) error {
		io.WriteString(stderr, "Error: invalid credentials\n")
		return errors.New("exit status 1")
	}}
	err := loginToRegistry(r, "registry.example.com")
	if err == nil || !strings.Contains(err.Error(), "invalid credentials") {
		t.Fatalf("expected the runtime's stderr in the error, got %v", err)
	}
}

func TestLoginToECR(t *testing.T) {
	t.Setenv("AWS_PROFILE", "dev")
	stubPrompts(t, "")
	origAWS := awsCommand
	t.Cleanup(func() { awsCommand = origAWS })
	var awsArgs []string
	awsCommand = func(args ...string) ([]byte, error) {
		awsArgs = args
		return []byte("ecr-token\n"), nil
	}
	r := &fakeRunner{}
	host := "123456789012.dkr.ecr.ap-southeast-2.amazonaws.com"
	if err := loginToRegistry(r, host); err != nil {
		t.Fatalf("loginToRegistry: %v", err)
	}
	wantAWS := []string{"ecr", "get-login-password", "--region", "ap-southeast-2", "--profile", "dev"}
	if !reflect.DeepEqual(awsArgs, wantAWS) {
		t.Fatalf("aws args = %v, want %v", awsArgs, wantAWS)
	}
	if !hasSubsequence(r.runIOCalls[0], []string{host, "--username", "AWS"}) || r.runIOStdin[0] != "ecr-token" {
		t.Fatalf("calls = %v stdin = %v", r.runIOCalls, r.runIOStdin)
	}

	awsCommand = func(args ...string) ([]byte, error) { return nil, errors.New("no credentials") }
	if err := loginToRegistry(&fakeRunner{}, host); err == nil {
		t.Fatal("expected an error when the AWS CLI fails")
	}
}

func TestReadSecretUsesTerminal(t *testing.T) {
	stubPrompts(t, "")
	readPassword = func() (string, error) { return " pw \n", nil }
	got, err := readSecret("Password: ")
	if err != nil || got != "pw" {
		t.Fatalf("readSecret = %q, %v", got, err)
	}
}
