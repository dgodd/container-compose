package main

import (
	"fmt"
	"log"
	"strings"
	"time"
)

// Seams so health polling can be tested without real waits.
var (
	sleep = time.Sleep
	now   = time.Now
)

// Compose defaults for healthcheck timing.
const (
	defaultHealthInterval      = 30 * time.Second
	defaultHealthTimeout       = 30 * time.Second
	defaultHealthStartInterval = 5 * time.Second
	defaultHealthRetries       = 3
)

// probeArgs returns the command to run inside the container, or false when
// the healthcheck is absent or disabled.
func (h *Healthcheck) probeArgs() ([]string, bool) {
	if h == nil || h.Disable || len(h.Test) == 0 {
		return nil, false
	}
	switch h.Test[0] {
	case "NONE":
		return nil, false
	case "CMD":
		if len(h.Test) < 2 {
			return nil, false
		}
		return h.Test[1:], true
	case "CMD-SHELL":
		if len(h.Test) < 2 {
			return nil, false
		}
		return []string{"/bin/sh", "-c", strings.Join(h.Test[1:], " ")}, true
	default:
		return h.Test, true
	}
}

func parseHealthDuration(field, value string, fallback time.Duration) (time.Duration, error) {
	if value == "" {
		return fallback, nil
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return 0, fmt.Errorf("invalid healthcheck %s %q", field, value)
	}
	return d, nil
}

// WaitHealthy runs the service's healthcheck via `container exec` until it
// passes. Failures during start_period do not count toward retries. A probe
// that runs longer than timeout is killed and counts as a failure.
func (s *Service) WaitHealthy(r Runner) error {
	probe, ok := s.Healthcheck.probeArgs()
	if !ok {
		return fmt.Errorf("service %s has no healthcheck", s.Key)
	}
	h := s.Healthcheck
	interval, err := parseHealthDuration("interval", h.Interval, defaultHealthInterval)
	if err != nil {
		return err
	}
	timeout, err := parseHealthDuration("timeout", h.Timeout, defaultHealthTimeout)
	if err != nil {
		return err
	}
	if timeout == 0 {
		timeout = defaultHealthTimeout
	}
	startInterval, err := parseHealthDuration("start_interval", h.StartInterval, defaultHealthStartInterval)
	if err != nil {
		return err
	}
	startPeriod, err := parseHealthDuration("start_period", h.StartPeriod, 0)
	if err != nil {
		return err
	}
	retries := defaultHealthRetries
	if h.Retries != nil && *h.Retries > 0 {
		retries = *h.Retries
	}

	begin := now()
	failures := 0
	args := append([]string{"exec", s.Name}, probe...)
	for {
		if interrupted() {
			return errInterrupted
		}
		_, err := r.OutputTimeout(timeout, args...)
		if err == nil {
			return nil
		}
		inStartPeriod := now().Sub(begin) < startPeriod
		wait := startInterval
		if !inStartPeriod {
			failures++
			if failures >= retries {
				return fmt.Errorf("service %s is unhealthy after %d failed checks: %w", s.Key, failures, err)
			}
			wait = interval
		}
		sleep(wait)
	}
}

// healthTracker waits for service_healthy dependencies, remembering results
// so a dependency shared by several services is checked once per command.
type healthTracker struct {
	config  *Config
	healthy map[string]bool
	failed  map[string]bool
}

func newHealthTracker(config *Config) *healthTracker {
	return &healthTracker{config: config, healthy: map[string]bool{}, failed: map[string]bool{}}
}

// markFailed records that a service could not be started, so services that
// depend on it are skipped.
func (t *healthTracker) markFailed(key string) { t.failed[key] = true }

// waitForDependencies blocks until the service's dependencies are ready.
func (t *healthTracker) waitForDependencies(r Runner, service *Service) error {
	// Report a failed dependency before spending time on health checks.
	for _, dep := range service.DependsOn {
		if t.failed[dep.Service] {
			return fmt.Errorf("dependency %s failed to start", dep.Service)
		}
	}
	for _, dep := range service.DependsOn {
		if dep.Condition != conditionHealthy || t.healthy[dep.Service] {
			continue
		}
		depService, ok := t.config.Services[dep.Service]
		if !ok {
			continue
		}
		log.Printf("Waiting for %s to be healthy\n", depService.Name)
		if err := depService.WaitHealthy(r); err != nil {
			t.failed[dep.Service] = true
			return fmt.Errorf("dependency %s: %w", dep.Service, err)
		}
		t.healthy[dep.Service] = true
	}
	return nil
}
