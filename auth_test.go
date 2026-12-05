package main

import (
	"errors"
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
	loginFunc = func(host string) error {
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
	loginFunc = func(host string) error { return errors.New("bad credentials") }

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
