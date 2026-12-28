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

func TestCompletedConditionWarns(t *testing.T) {
	path := writeCompose(t, `services:
  migrate:
    image: app:1
  web:
    image: app:1
    depends_on:
      migrate:
        condition: service_completed_successfully
`)
	config, err := getConfig(path, "p")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	warnings := strings.Join(config.Warnings(), "\n")
	if !strings.Contains(warnings, "service_completed_successfully") {
		t.Fatalf("expected a warning, got %q", warnings)
	}
}
