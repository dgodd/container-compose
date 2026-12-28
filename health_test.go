package main

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

const healthyCompose = `services:
  db:
    image: postgres:16
    healthcheck:
      test: ["CMD", "pg_isready"]
      interval: 2s
      retries: 2
  web:
    image: nginx:1
    depends_on:
      db:
        condition: service_healthy
`

// healthRunner fails the first `failures` health probes, then succeeds.
func healthRunner(failures int) *fakeRunner {
	probes := 0
	return runtimeRunner(func(args []string) ([]byte, error) {
		if args[0] == "exec" {
			probes++
			if probes <= failures {
				return nil, errors.New("not ready")
			}
			return nil, nil
		}
		return nil, ErrContainerNotFound
	})
}

func createdNames(r *fakeRunner) []string {
	var names []string
	for _, call := range r.runStderrCalls {
		for i := 0; i+1 < len(call); i++ {
			if call[i] == "--name" {
				names = append(names, call[i+1])
			}
		}
	}
	return names
}

func TestUpWaitsForHealthyDependency(t *testing.T) {
	path := writeCompose(t, healthyCompose)
	r := healthRunner(1)
	var waits []time.Duration
	originalSleep := sleep
	t.Cleanup(func() { sleep = originalSleep })
	sleep = func(d time.Duration) { waits = append(waits, d) }

	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-db", "p-web"}) {
		t.Fatalf("created %v", got)
	}
	var probes [][]string
	for _, call := range r.outputCalls {
		if call[0] == "exec" {
			probes = append(probes, call)
		}
	}
	if want := [][]string{{"exec", "p-db", "pg_isready"}, {"exec", "p-db", "pg_isready"}}; !reflect.DeepEqual(probes, want) {
		t.Fatalf("probes = %v, want %v", probes, want)
	}
	if want := []time.Duration{2 * time.Second}; !reflect.DeepEqual(waits, want) {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
}

func TestUpFailsWhenDependencyUnhealthy(t *testing.T) {
	path := writeCompose(t, healthyCompose)
	r := healthRunner(100)
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-db"}) {
		t.Fatalf("web should not be created when db is unhealthy; created %v", got)
	}
}

func TestWaitHealthyStartPeriodDoesNotCountFailures(t *testing.T) {
	retries := 1
	service := &Service{Key: "db", Name: "p-db", Healthcheck: &Healthcheck{
		Test:          HealthTest{"CMD", "true"},
		StartPeriod:   "10s",
		StartInterval: "1s",
		Retries:       &retries,
	}}
	clock := time.Unix(0, 0)
	originalNow, originalSleep := now, sleep
	t.Cleanup(func() { now, sleep = originalNow, originalSleep })
	now = func() time.Time { return clock }
	sleep = func(d time.Duration) { clock = clock.Add(d) }

	// Three failures inside the 10s start period, then success: with
	// retries=1 this would fail if start-period failures counted.
	r := healthRunner(3)
	if err := service.WaitHealthy(r); err != nil {
		t.Fatalf("WaitHealthy: %v", err)
	}
	if clock.Sub(time.Unix(0, 0)) != 3*time.Second {
		t.Fatalf("waited %v, want 3s of start_interval", clock.Sub(time.Unix(0, 0)))
	}
}

func TestWaitHealthyErrors(t *testing.T) {
	if err := (&Service{Key: "db"}).WaitHealthy(&fakeRunner{}); err == nil || !strings.Contains(err.Error(), "no healthcheck") {
		t.Fatalf("expected a missing healthcheck error, got %v", err)
	}
	bad := &Service{Key: "db", Healthcheck: &Healthcheck{Test: HealthTest{"CMD", "true"}, Interval: "soon"}}
	if err := bad.WaitHealthy(&fakeRunner{}); err == nil {
		t.Fatal("expected an error for an invalid interval")
	}
	stubInterrupted(t, true)
	ok := &Service{Key: "db", Healthcheck: &Healthcheck{Test: HealthTest{"CMD", "true"}}}
	if err := ok.WaitHealthy(&fakeRunner{}); !errors.Is(err, errInterrupted) {
		t.Fatalf("expected errInterrupted, got %v", err)
	}
}

func TestRunWaitsForHealthyDependency(t *testing.T) {
	path := writeCompose(t, healthyCompose)
	r := healthRunner(0)
	if code := run([]string{"-f", path, "run", "web", "echo"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	probed := false
	for _, call := range r.outputCalls {
		if call[0] == "exec" {
			probed = true
		}
	}
	if !probed {
		t.Fatal("expected run to wait for the healthy dependency")
	}
}

const completionCompose = `services:
  migrate:
    image: app:1
  web:
    image: app:1
    depends_on:
      migrate:
        condition: service_completed_successfully
`

func TestUpRunsCompletionDependencyInForeground(t *testing.T) {
	path := writeCompose(t, completionCompose)
	r := runtimeRunner(nil)
	if code := run([]string{"-f", path, "-p", "p", "up"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-migrate", "p-web"}) {
		t.Fatalf("created %v", got)
	}
	migrate := r.runStderrCalls[0]
	for _, flag := range []string{"--detach", "-i", "-t"} {
		if hasSubsequence(migrate, []string{flag}) {
			t.Errorf("foreground run should not pass %s: %v", flag, migrate)
		}
	}
	if !hasSubsequence(r.runStderrCalls[1], []string{"--detach"}) {
		t.Errorf("web should run detached: %v", r.runStderrCalls[1])
	}
	// Attached up follows only the long-running service.
	var logs [][]string
	for _, call := range r.runCalls {
		if call[0] == "logs" {
			logs = append(logs, call)
		}
	}
	if !reflect.DeepEqual(logs, [][]string{{"logs", "-f", "p-web"}}) {
		t.Fatalf("logs calls = %v", logs)
	}
}

func TestUpSkipsDependentsWhenCompletionFails(t *testing.T) {
	path := writeCompose(t, completionCompose)
	r := runtimeRunner(nil)
	r.runStderrFn = func(args []string) (string, error) {
		if hasSubsequence(args, []string{"--name", "p-migrate"}) {
			return "", errors.New("exit status 3")
		}
		return "", nil
	}
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-migrate"}) {
		t.Fatalf("web should not start after a failed migration; created %v", got)
	}
}

func TestCompletionDependencyRestartsStoppedContainerAttached(t *testing.T) {
	path := writeCompose(t, completionCompose)
	config, err := getConfig(path, "p")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	hash, err := config.Services["migrate"].DesiredConfigHash()
	if err != nil {
		t.Fatal(err)
	}
	r := runtimeRunner(func(args []string) ([]byte, error) {
		if args[0] == "inspect" && args[1] == "p-migrate" {
			return []byte(`[{"configuration":{"labels":{"` + labelConfigHash + `":"` + hash + `"}},"status":{"state":"stopped"}}]`), nil
		}
		return nil, ErrContainerNotFound
	})
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if len(r.runCalls) == 0 || !reflect.DeepEqual(r.runCalls[0], []string{"start", "--attach", "p-migrate"}) {
		t.Fatalf("calls = %v", r.runCalls)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-web"}) {
		t.Fatalf("created %v", got)
	}
}

func TestCompletionDependencyWaitsForRunningContainer(t *testing.T) {
	path := writeCompose(t, completionCompose)
	config, err := getConfig(path, "p")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	hash, _ := config.Services["migrate"].DesiredConfigHash()
	inspects := 0
	r := runtimeRunner(func(args []string) ([]byte, error) {
		if args[0] == "inspect" && args[1] == "p-migrate" {
			inspects++
			state := "running"
			if inspects > 2 {
				state = "stopped"
			}
			return []byte(`[{"configuration":{"labels":{"` + labelConfigHash + `":"` + hash + `"}},"status":{"state":"` + state + `"}}]`), nil
		}
		return nil, ErrContainerNotFound
	})
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitOK {
		t.Fatalf("exit = %d", code)
	}
	if inspects != 3 {
		t.Fatalf("inspects = %d, want 3", inspects)
	}
	if got := createdNames(r); !reflect.DeepEqual(got, []string{"p-web"}) {
		t.Fatalf("created %v", got)
	}
}

func TestForegroundRunKeepsConfigHash(t *testing.T) {
	service := &Service{Name: "p-migrate", Project: "p", Key: "migrate", Image: "app:1"}
	args, err := service.RunArgs(RunOptions{Foreground: true})
	if err != nil {
		t.Fatal(err)
	}
	want, _ := service.DesiredConfigHash()
	if !hasSubsequence(args, []string{"--label", labelConfigHash + "=" + want}) {
		t.Fatalf("foreground run should carry the detached config hash: %v", args)
	}
}

func TestHealthcheckTimeout(t *testing.T) {
	for _, tc := range []struct {
		timeout string
		want    time.Duration
	}{{"", 30 * time.Second}, {"4s", 4 * time.Second}, {"0s", 30 * time.Second}} {
		service := &Service{Key: "db", Name: "p-db", Healthcheck: &Healthcheck{Test: HealthTest{"CMD", "true"}, Timeout: tc.timeout}}
		r := healthRunner(0)
		if err := service.WaitHealthy(r); err != nil {
			t.Fatalf("WaitHealthy: %v", err)
		}
		if !reflect.DeepEqual(r.timeouts, []time.Duration{tc.want}) {
			t.Errorf("timeout %q: probes used %v, want %v", tc.timeout, r.timeouts, tc.want)
		}
	}
	bad := &Service{Key: "db", Healthcheck: &Healthcheck{Test: HealthTest{"CMD", "true"}, Timeout: "-1s"}}
	if err := bad.WaitHealthy(&fakeRunner{}); err == nil {
		t.Fatal("expected an error for a negative timeout")
	}
}

func TestFailedDependencyReportedBeforeHealthWait(t *testing.T) {
	path := writeCompose(t, `services:
  migrate:
    image: app:1
  db:
    image: postgres:16
    healthcheck:
      test: ["CMD", "pg_isready"]
  web:
    image: app:1
    depends_on:
      db:
        condition: service_healthy
      migrate:
        condition: service_completed_successfully
`)
	r := healthRunner(0)
	r.runStderrFn = func(args []string) (string, error) {
		if hasSubsequence(args, []string{"--name", "p-migrate"}) {
			return "", errors.New("exit status 1")
		}
		return "", nil
	}
	if code := run([]string{"-f", path, "-p", "p", "up", "-d"}, r); code != exitFailure {
		t.Fatalf("exit = %d, want %d", code, exitFailure)
	}
	for _, call := range r.outputCalls {
		if call[0] == "exec" {
			t.Fatalf("should not probe db once migrate has failed: %v", r.outputCalls)
		}
	}
}
