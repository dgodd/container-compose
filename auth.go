package main

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"regexp"
	"strings"

	"golang.org/x/term"
)

// loginFunc is a seam so the auth-retry path can be tested without touching a
// real registry.
var loginFunc = loginToRegistry

// runContainerWithAuthRetry runs `container <args...>` through the runner and,
// if it fails with a registry authentication error, attempts to log in to the
// image's registry and retries once.
func runContainerWithAuthRetry(r Runner, args []string, image string) error {
	stderrOut, err := r.RunCaptureStderr(args...)
	if err == nil || !isAuthError(stderrOut) {
		return err
	}
	host := registryHost(image)
	if host == "" {
		return err
	}
	log.Printf("Authentication required for registry %s, attempting login...\n", host)
	if loginErr := loginFunc(r, host); loginErr != nil {
		return fmt.Errorf("%s (auto-login failed: %v)", strings.TrimSpace(stderrOut), loginErr)
	}
	_, err = r.RunCaptureStderr(args...)
	return err
}

// isAuthError reports whether container output looks like a registry
// authentication failure (e.g. a 401 from Docker Hub or ECR).
func isAuthError(output string) bool {
	lower := strings.ToLower(output)
	return strings.Contains(output, "401") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "access denied") ||
		strings.Contains(lower, "no credentials found")
}

// registryHost extracts the registry hostname from an image reference, or
// returns "" if the image uses the default registry (Docker Hub), which needs
// no login.
func registryHost(image string) string {
	ref := image
	if idx := strings.Index(ref, "@"); idx != -1 {
		ref = ref[:idx]
	}
	parts := strings.SplitN(ref, "/", 2)
	if len(parts) < 2 {
		return ""
	}
	first := parts[0]
	if strings.Contains(first, ".") || strings.Contains(first, ":") || first == "localhost" {
		return first
	}
	return ""
}

var ecrHostPattern = regexp.MustCompile(`^\d+\.dkr\.ecr\.([a-z0-9-]+)\.amazonaws\.com$`)

// loginToRegistry logs the container runtime in to the given registry host.
// For AWS ECR hosts it uses the AWS CLI (via AWS_PROFILE, or a prompt if
// unset) to mint a short-lived password. For any other registry it uses
// CONTAINER_REGISTRY_USERNAME/CONTAINER_REGISTRY_PASSWORD, or prompts for them
// if unset.
func loginToRegistry(r Runner, host string) error {
	if m := ecrHostPattern.FindStringSubmatch(host); m != nil {
		return loginToECR(r, host, m[1])
	}
	return loginGeneric(r, host)
}

// awsCommand runs the AWS CLI and returns its stdout. It is a variable so
// tests can stub it.
var awsCommand = func(args ...string) ([]byte, error) {
	cmd := exec.Command("aws", args...)
	var out, stderr bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return out.Bytes(), nil
}

func loginToECR(r Runner, host, region string) error {
	profile := os.Getenv("AWS_PROFILE")
	if profile == "" {
		var err error
		profile, err = readLine(fmt.Sprintf("AWS profile for %s (blank for default credentials): ", host))
		if err != nil {
			return err
		}
	}

	args := []string{"ecr", "get-login-password", "--region", region}
	if profile != "" {
		args = append(args, "--profile", profile)
	}
	out, err := awsCommand(args...)
	if err != nil {
		return fmt.Errorf("aws ecr get-login-password failed: %w", err)
	}
	return containerRegistryLogin(r, host, "AWS", strings.TrimSpace(string(out)))
}

func loginGeneric(r Runner, host string) error {
	username := os.Getenv("CONTAINER_REGISTRY_USERNAME")
	if username == "" {
		var err error
		if username, err = readLine(fmt.Sprintf("Username for %s: ", host)); err != nil {
			return err
		}
	}
	password := os.Getenv("CONTAINER_REGISTRY_PASSWORD")
	if password == "" {
		var err error
		if password, err = readSecret(fmt.Sprintf("Password for %s: ", host)); err != nil {
			return err
		}
	}
	return containerRegistryLogin(r, host, username, password)
}

func containerRegistryLogin(r Runner, host, username, password string) error {
	var stderr bytes.Buffer
	err := r.RunIO(strings.NewReader(password), nil, &stderr,
		"registry", "login", host, "--username", username, "--password-stdin")
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return fmt.Errorf("container registry login failed: %s", msg)
		}
		return fmt.Errorf("container registry login failed: %w", err)
	}
	log.Printf("Logged in to registry %s\n", host)
	return nil
}

// Prompt I/O. A single shared reader is used so that consecutive prompts do
// not lose input that an earlier reader buffered (e.g. piped stdin).
var (
	promptIn            = bufio.NewReader(os.Stdin)
	promptOut io.Writer = os.Stderr
	// readPassword reads a line from the terminal with echo disabled. It
	// returns errNotTerminal when stdin is not a terminal.
	readPassword = func() (string, error) {
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return "", errNotTerminal
		}
		b, err := term.ReadPassword(fd)
		return string(b), err
	}
)

var errNotTerminal = errors.New("stdin is not a terminal")

// readLine prompts on stderr and reads a line of input from stdin.
func readLine(prompt string) (string, error) {
	fmt.Fprint(promptOut, prompt)
	line, err := promptIn.ReadString('\n')
	if err != nil && !(errors.Is(err, io.EOF) && line != "") {
		if errors.Is(err, io.EOF) {
			return "", fmt.Errorf("no input for prompt %q", strings.TrimSpace(prompt))
		}
		return "", err
	}
	return strings.TrimSpace(line), nil
}

// readSecret prompts on stderr and reads a line of input, with terminal echo
// disabled when stdin is a terminal.
func readSecret(prompt string) (string, error) {
	pw, err := func() (string, error) {
		fmt.Fprint(promptOut, prompt)
		defer fmt.Fprintln(promptOut)
		return readPassword()
	}()
	if err == nil {
		return strings.TrimSpace(pw), nil
	}
	if !errors.Is(err, errNotTerminal) {
		return "", err
	}
	return readLine("")
}
