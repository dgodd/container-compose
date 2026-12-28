package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
	"time"
)

// cmdEnv is what every command handler receives.
type cmdEnv struct {
	config   *Config
	r        Runner
	profiles []string
	def      *commandDef
}

func reportError(err error) { log.Println("ERROR:", err) }

func serviceError(service *Service, err error) error {
	return fmt.Errorf("service %s: %w", service.Name, err)
}

// outcome accumulates failures across a multi-service command.
type outcome struct{ failed bool }

func (o *outcome) fail(err error) {
	reportError(err)
	o.failed = true
}

func (o *outcome) code() int {
	switch {
	case interrupted():
		return exitInterrupted
	case o.failed:
		return exitFailure
	default:
		return exitOK
	}
}

// selectedServices returns services in dependency order. With no explicit
// names it filters by the active profiles; with names it optionally pulls in
// their transitive dependencies.
func selectedServices(config *Config, names, activeProfiles []string, withDependencies bool) ([]*Service, error) {
	if len(names) == 0 {
		return servicesByProfile(config, activeProfiles), nil
	}

	wanted := map[string]bool{}
	var add func(key string) error
	add = func(key string) error {
		if wanted[key] {
			return nil
		}
		service, ok := config.Services[key]
		if !ok {
			return fmt.Errorf("unknown service: %s", key)
		}
		wanted[key] = true
		if withDependencies {
			for _, dep := range service.DependsOn.Names() {
				if _, ok := config.Services[dep]; ok {
					if err := add(dep); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	for _, name := range names {
		if err := add(name); err != nil {
			return nil, err
		}
	}

	var services []*Service
	for _, service := range sortedServices(config) {
		if wanted[service.Key] {
			services = append(services, service)
		}
	}
	return services, nil
}

func selectionWithNames(config *Config, names []string, withDependencies bool) ([]*Service, error) {
	if len(names) == 0 {
		return sortedServices(config), nil
	}
	return selectedServices(config, names, nil, withDependencies)
}

type startOptions struct {
	names         []string
	forceRecreate bool
	noRecreate    bool
	removeOrphans bool
}

func startOptionsFrom(p *parsedArgs) (startOptions, error) {
	opts := startOptions{
		names:         p.Args,
		forceRecreate: p.Bool("force-recreate"),
		noRecreate:    p.Bool("no-recreate"),
		removeOrphans: p.Bool("remove-orphans"),
	}
	if opts.forceRecreate && opts.noRecreate {
		return opts, fmt.Errorf("--force-recreate and --no-recreate are mutually exclusive")
	}
	return opts, nil
}

func cmdStart(env *cmdEnv, p *parsedArgs) int {
	opts, err := startOptionsFrom(p)
	if err != nil {
		return usageError(env.def, err)
	}
	_, code := startServices(env, opts)
	return code
}

// cmdUp starts services and, unless --detach is given, follows their logs.
// When the log stream ends because of Ctrl-C, the services are stopped.
func cmdUp(env *cmdEnv, p *parsedArgs) int {
	opts, err := startOptionsFrom(p)
	if err != nil {
		return usageError(env.def, err)
	}
	services, code := startServices(env, opts)
	if code != exitOK || p.Bool("detach") {
		return code
	}
	// Run-to-completion services have already exited; follow the rest.
	completion := completionServices(services)
	var longRunning []*Service
	for _, s := range services {
		if !completion[s.Key] {
			longRunning = append(longRunning, s)
		}
	}
	services = longRunning
	if followLogs(env.r, services, 0) != nil && !interrupted() {
		code = exitFailure
	}
	if interrupted() {
		log.Println("Stopping services...")
		stopServices(env.r, services)
		return exitInterrupted
	}
	return code
}

func startServices(env *cmdEnv, opts startOptions) ([]*Service, int) {
	config, r := env.config, env.r
	services, err := selectedServices(config, opts.names, env.profiles, true)
	if err != nil {
		return nil, usageError(env.def, err)
	}

	var result outcome
	if err := config.EnsureNetworks(r); err != nil {
		result.fail(err)
	}
	if err := config.EnsureVolumes(r); err != nil {
		result.fail(err)
	}
	health := newHealthTracker(config)
	completion := completionServices(services)
	for _, service := range services {
		if interrupted() {
			break
		}
		if err := health.waitForDependencies(r, service); err != nil {
			health.markFailed(service.Key)
			result.fail(serviceError(service, err))
			continue
		}
		start := startService
		if completion[service.Key] {
			start = runToCompletion
		}
		if err := start(r, service, opts); err != nil {
			health.markFailed(service.Key)
			result.fail(serviceError(service, err))
		}
	}
	if !result.failed && !interrupted() && opts.removeOrphans {
		if err := removeOrphans(config, r); err != nil {
			result.fail(err)
		}
	}
	return services, result.code()
}

// completionServices returns the keys of services that another of the given
// services depends on with `condition: service_completed_successfully`.
func completionServices(services []*Service) map[string]bool {
	keys := map[string]bool{}
	for _, s := range services {
		for _, dep := range s.DependsOn {
			if dep.Condition == conditionCompleted {
				keys[dep.Service] = true
			}
		}
	}
	return keys
}

// runToCompletion runs a service in the foreground and returns an error
// unless it exits with status 0. Services after it in dependency order
// therefore only start once it has completed successfully.
func runToCompletion(r Runner, service *Service, opts startOptions) error {
	inspectData, err := service.Inspect(r)
	switch {
	case errors.Is(err, ErrContainerNotFound):
		log.Printf("Running service %s to completion\n", service.Name)
		if err := service.EnsureImage(r); err != nil {
			return err
		}
		return service.Start(r, RunOptions{Foreground: true})
	case err != nil:
		return err
	}

	recreate, reason := opts.forceRecreate, "--force-recreate"
	if !recreate && !opts.noRecreate {
		changed, changeReason, err := service.NeedsRecreate(inspectData)
		if err != nil {
			return err
		}
		recreate, reason = changed, changeReason
	}
	if recreate {
		log.Printf("Recreating service %s (%s) and running it to completion\n", service.Name, reason)
		if err := service.EnsureImage(r); err != nil {
			return err
		}
		if inspectData.Status.State == "running" {
			if err := service.Stop(r); err != nil {
				return err
			}
		}
		if err := service.Remove(r); err != nil {
			return err
		}
		return service.Start(r, RunOptions{Foreground: true})
	}

	if inspectData.Status.State == "running" {
		// Already started by someone else: wait for it to stop. The runtime
		// does not report the exit status of a container we did not attach to.
		log.Printf("Waiting for running service %s to finish\n", service.Name)
		for inspectData.Status.State == "running" {
			if interrupted() {
				return errInterrupted
			}
			sleep(time.Second)
			if inspectData, err = service.Inspect(r); err != nil {
				return err
			}
		}
		log.Printf("Service %s finished; its exit status is not available, so it is treated as successful\n", service.Name)
		return nil
	}
	log.Printf("Running service %s to completion\n", service.Name)
	return service.StartAttached(r)
}

// startService brings one service to the running state, creating, starting
// or recreating its container as needed.
func startService(r Runner, service *Service, opts startOptions) error {
	inspectData, err := service.Inspect(r)
	switch {
	case errors.Is(err, ErrContainerNotFound):
		log.Printf("Starting service %s\n", service.Name)
		if err := service.EnsureImage(r); err != nil {
			return err
		}
		return service.Start(r, RunOptions{Detach: true})
	case err != nil:
		return err
	}

	recreate, reason := opts.forceRecreate, "--force-recreate"
	if !recreate {
		changed, changeReason, err := service.NeedsRecreate(inspectData)
		if err != nil {
			return err
		}
		if changed && opts.noRecreate {
			log.Printf("Service %s needs recreation (%s), but --no-recreate was given\n", service.Name, changeReason)
		} else if changed {
			recreate, reason = true, changeReason
		}
	}
	if recreate {
		log.Printf("Recreating service %s (%s)\n", service.Name, reason)
		return recreateService(r, service, inspectData)
	}
	if inspectData.Status.State == "running" {
		log.Printf("Service %s is already running\n", service.Name)
		return nil
	}
	log.Printf("Starting existing container %s\n", service.Name)
	return service.StartExisting(r)
}

func recreateService(r Runner, service *Service, data *InspectData) error {
	// Pull before removing the old container so a failed pull leaves it intact.
	if err := service.EnsureImage(r); err != nil {
		return err
	}
	if data.Status.State == "running" {
		if err := service.Stop(r); err != nil {
			return err
		}
	}
	if err := service.Remove(r); err != nil {
		return err
	}
	return service.Start(r, RunOptions{Detach: true})
}

func removeOrphans(config *Config, r Runner) error {
	orphans, err := config.OrphanContainers(r)
	if err != nil {
		return err
	}
	failed := 0
	for _, orphan := range orphans {
		log.Printf("Removing orphan container %s (service %s)\n", orphan.Name, orphan.Service)
		if err := orphan.Remove(r); err != nil {
			reportError(fmt.Errorf("orphan %s: %w", orphan.Name, err))
			failed++
		}
	}
	if failed > 0 {
		return fmt.Errorf("failed to remove %d orphan container(s)", failed)
	}
	return nil
}

// stopServices stops services in reverse dependency order, reporting errors.
// It deliberately ignores interrupts: it is also the cleanup path after one.
func stopServices(r Runner, services []*Service) bool {
	ok := true
	for i := len(services) - 1; i >= 0; i-- {
		service := services[i]
		log.Printf("Stopping service %s\n", service.Name)
		if err := service.Stop(r); err != nil {
			reportError(serviceError(service, err))
			ok = false
		}
	}
	return ok
}

func cmdStop(env *cmdEnv, p *parsedArgs) int {
	services, err := selectionWithNames(env.config, p.Args, false)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	// Stop dependents before their dependencies.
	for i := len(services) - 1; i >= 0 && !interrupted(); i-- {
		service := services[i]
		log.Printf("Stopping service %s\n", service.Name)
		if err := service.Stop(env.r); err != nil {
			result.fail(serviceError(service, err))
		}
	}
	return result.code()
}

func cmdDown(env *cmdEnv, p *parsedArgs) int {
	config, r := env.config, env.r
	services, err := selectionWithNames(config, p.Args, false)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	for i := len(services) - 1; i >= 0 && !interrupted(); i-- {
		service := services[i]
		inspectData, err := service.Inspect(r)
		if errors.Is(err, ErrContainerNotFound) {
			log.Printf("Service %s is not created\n", service.Name)
			continue
		}
		if err != nil {
			result.fail(serviceError(service, err))
			continue
		}
		if inspectData.Status.State == "running" {
			log.Printf("Stopping service %s\n", service.Name)
			if err := service.Stop(r); err != nil {
				result.fail(serviceError(service, err))
				continue
			}
		}
		log.Printf("Removing service %s\n", service.Name)
		if err := service.Remove(r); err != nil {
			result.fail(serviceError(service, err))
		}
	}
	if interrupted() {
		return result.code()
	}
	if p.Bool("remove-orphans") {
		if err := removeOrphans(config, r); err != nil {
			result.fail(err)
		}
	}
	// Project-wide down also removes networks (and, with -v, volumes) that
	// this tool created for the project.
	if len(p.Args) == 0 {
		if err := config.RemoveNetworks(r); err != nil {
			result.fail(err)
		}
		if p.Bool("volumes") {
			if err := config.RemoveVolumes(r); err != nil {
				result.fail(err)
			}
		}
	}
	return result.code()
}

func cmdRestart(env *cmdEnv, p *parsedArgs) int {
	config, r := env.config, env.r
	services, err := selectionWithNames(config, p.Args, true)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	if err := config.EnsureNetworks(r); err != nil {
		result.fail(err)
		return result.code()
	}
	if err := config.EnsureVolumes(r); err != nil {
		result.fail(err)
		return result.code()
	}
	for _, service := range services {
		if interrupted() {
			break
		}
		log.Printf("Restarting service %s\n", service.Name)
		if err := service.RestartService(r); err != nil {
			result.fail(serviceError(service, err))
		}
	}
	return result.code()
}

func cmdRm(env *cmdEnv, p *parsedArgs) int {
	r := env.r
	force := p.Bool("force")
	services, err := selectionWithNames(env.config, p.Args, false)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	for _, service := range services {
		if interrupted() {
			break
		}
		inspectData, err := service.Inspect(r)
		if errors.Is(err, ErrContainerNotFound) {
			continue
		}
		if err != nil {
			result.fail(serviceError(service, err))
			continue
		}
		if inspectData.Status.State == "running" {
			if !force {
				result.fail(fmt.Errorf("service %s is running; stop it first or use --force", service.Name))
				continue
			}
			log.Printf("Stopping service %s\n", service.Name)
			if err := service.Stop(r); err != nil {
				result.fail(serviceError(service, err))
				continue
			}
		}
		log.Printf("Removing service %s\n", service.Name)
		if err := service.Remove(r); err != nil {
			result.fail(serviceError(service, err))
		}
	}
	return result.code()
}

type statusRow struct {
	Name    string
	Service string
	State   string
	Image   string
}

func buildStatusRows(config *Config, r Runner, profiles []string, showAll bool) ([]statusRow, bool) {
	services := servicesByProfile(config, profiles)
	var rows []statusRow
	notRunning := false
	listed := map[string]bool{}
	for _, service := range services {
		listed[service.Name] = true
		inspectData, err := service.Inspect(r)
		switch {
		case errors.Is(err, ErrContainerNotFound):
			rows = append(rows, statusRow{service.Name, service.Key, "not created", service.Image})
			notRunning = true
		case err != nil:
			reportError(serviceError(service, err))
			rows = append(rows, statusRow{service.Name, service.Key, "error", service.Image})
			notRunning = true
		default:
			image := service.Image
			if ref := inspectData.Configuration.Image.Reference; ref != "" {
				image = ref
			}
			rows = append(rows, statusRow{service.Name, service.Key, inspectData.Status.State, image})
			if inspectData.Status.State != "running" {
				notRunning = true
			}
		}
	}
	if showAll {
		containers, err := config.ProjectContainers(r)
		if err != nil {
			reportError(err)
			notRunning = true
		} else {
			for _, container := range containers {
				if listed[container.Name] {
					continue
				}
				rows = append(rows, statusRow{container.Name, container.Service, container.State, container.Image})
			}
		}
	}
	return rows, notRunning
}

func cmdStatus(env *cmdEnv, p *parsedArgs) int {
	if len(p.Args) > 0 {
		return usageError(env.def, fmt.Errorf("unexpected argument: %s", p.Args[0]))
	}
	rows, notRunning := buildStatusRows(env.config, env.r, env.profiles, p.Bool("all"))
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSERVICE\tSTATUS\tIMAGE")
	for _, row := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", row.Name, row.Service, row.State, row.Image)
	}
	w.Flush()
	if notRunning {
		return exitFailure
	}
	return exitOK
}

func cmdPull(env *cmdEnv, p *parsedArgs) int {
	services, err := selectedServices(env.config, p.Args, env.profiles, false)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	for _, service := range services {
		if interrupted() {
			break
		}
		log.Printf("Pulling image for service %s (%s)\n", service.Name, service.Image)
		if err := service.Pull(env.r); err != nil {
			result.fail(serviceError(service, err))
		}
	}
	return result.code()
}

func cmdExec(env *cmdEnv, p *parsedArgs) int {
	service, ok := env.config.Services[p.Args[0]]
	if !ok {
		return usageError(env.def, fmt.Errorf("unknown service: %s", p.Args[0]))
	}
	var result outcome
	if err := service.Exec(env.r, p.Args[1:]); err != nil {
		result.fail(serviceError(service, err))
	}
	return result.code()
}

func cmdLogin(env *cmdEnv, p *parsedArgs) int {
	services, err := selectedServices(env.config, p.Args, env.profiles, false)
	if err != nil {
		return usageError(env.def, err)
	}
	seen := map[string]bool{}
	var result outcome
	for _, service := range services {
		if interrupted() {
			break
		}
		host := registryHost(service.Image)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		log.Printf("Logging in to registry %s\n", host)
		if err := loginFunc(env.r, host); err != nil {
			result.fail(fmt.Errorf("registry %s: %w", host, err))
		}
	}
	return result.code()
}

func cmdLogs(env *cmdEnv, p *parsedArgs) int {
	tail := p.Count("tail")
	services, err := selectedServices(env.config, p.Args, env.profiles, false)
	if err != nil {
		return usageError(env.def, err)
	}
	var result outcome
	if p.Bool("follow") {
		if err := followLogs(env.r, services, tail); err != nil {
			result.fail(err)
		}
		return result.code()
	}
	prefixes := newLogPrefixes(services)
	for _, service := range services {
		if interrupted() {
			break
		}
		stdout, stderr := prefixes.writers(service)
		err := service.Logs(env.r, false, tail, stdout, stderr)
		prefixes.flush(service)
		if err != nil {
			result.fail(serviceError(service, err))
		}
	}
	return result.code()
}

// followLogs streams logs for all services concurrently until every stream
// ends (for example, on Ctrl-C).
func followLogs(r Runner, services []*Service, tail int) error {
	prefixes := newLogPrefixes(services)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []string
	for _, service := range services {
		wg.Add(1)
		go func(s *Service) {
			defer wg.Done()
			stdout, stderr := prefixes.writers(s)
			err := s.Logs(r, true, tail, stdout, stderr)
			prefixes.flush(s)
			if err != nil && !interrupted() {
				mu.Lock()
				failures = append(failures, s.Name)
				mu.Unlock()
				reportError(serviceError(s, err))
			}
		}(service)
	}
	wg.Wait()
	if len(failures) > 0 {
		return fmt.Errorf("log streaming failed for %s", strings.Join(failures, ", "))
	}
	return nil
}

// logPrefixes builds per-service writers that prefix each line with the
// padded service name. With a single service, output is passed through as is.
type logPrefixes struct {
	out, errOut map[string]*prefixWriter
}

func newLogPrefixes(services []*Service) *logPrefixes {
	lp := &logPrefixes{out: map[string]*prefixWriter{}, errOut: map[string]*prefixWriter{}}
	if len(services) < 2 {
		return lp
	}
	width := 0
	for _, s := range services {
		width = max(width, len(s.Key))
	}
	var outMu, errMu sync.Mutex
	for _, s := range services {
		prefix := fmt.Sprintf("%-*s | ", width, s.Key)
		lp.out[s.Key] = &prefixWriter{prefix: prefix, w: os.Stdout, mu: &outMu}
		lp.errOut[s.Key] = &prefixWriter{prefix: prefix, w: os.Stderr, mu: &errMu}
	}
	return lp
}

// writers returns nil writers (meaning "inherit stdout/stderr") when no
// prefixing is needed.
func (lp *logPrefixes) writers(s *Service) (io.Writer, io.Writer) {
	out, ok := lp.out[s.Key]
	if !ok {
		return nil, nil
	}
	return out, lp.errOut[s.Key]
}

func (lp *logPrefixes) flush(s *Service) {
	if out, ok := lp.out[s.Key]; ok {
		out.Flush()
		lp.errOut[s.Key].Flush()
	}
}

// prefixWriter writes complete lines, each prefixed, to w. Partial lines are
// buffered until a newline arrives or Flush is called. mu is shared between
// writers targeting the same stream so lines never interleave.
type prefixWriter struct {
	prefix string
	w      io.Writer
	mu     *sync.Mutex
	buf    bytes.Buffer
}

func (p *prefixWriter) Write(b []byte) (int, error) {
	p.buf.Write(b)
	for {
		line, err := p.buf.ReadBytes('\n')
		if err != nil {
			// Incomplete line: keep it for the next write.
			p.buf.Reset()
			p.buf.Write(line)
			return len(b), nil
		}
		if werr := p.writeLine(line); werr != nil {
			return len(b), werr
		}
	}
}

func (p *prefixWriter) Flush() {
	if p.buf.Len() > 0 {
		line := append(p.buf.Bytes(), '\n')
		p.buf.Reset()
		_ = p.writeLine(line)
	}
}

func (p *prefixWriter) writeLine(line []byte) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, err := p.w.Write(append([]byte(p.prefix), line...))
	return err
}

func cmdRun(env *cmdEnv, p *parsedArgs) int {
	config, r := env.config, env.r
	service, ok := config.Services[p.Args[0]]
	if !ok {
		return usageError(env.def, fmt.Errorf("unknown service: %s", p.Args[0]))
	}
	// Extra mounts from -v/--volume are added to the service's own.
	volumes := append(VolumeList(nil), service.Volumes...)
	for _, spec := range p.Strings("volume") {
		v, err := parseVolumeSpec(spec)
		if err != nil {
			return usageError(env.def, err)
		}
		volumes = append(volumes, config.resolveVolume(v))
	}
	var result outcome
	if err := config.EnsureNetworks(r); err != nil {
		result.fail(err)
		return result.code()
	}
	if err := config.EnsureVolumes(r); err != nil {
		result.fail(err)
		return result.code()
	}
	if err := newHealthTracker(config).waitForDependencies(r, service); err != nil {
		result.fail(serviceError(service, err))
		return result.code()
	}
	if err := service.EnsureImage(r); err != nil {
		result.fail(serviceError(service, err))
		return result.code()
	}
	// Use a distinct, one-off container name so an attached `run` does not
	// clobber the service's long-lived container.
	oneOff := *service
	oneOff.Name = fmt.Sprintf("%s-run-%d", service.Name, os.Getpid())
	oneOff.Volumes = volumes
	log.Printf("Running service %s\n", service.Name)
	if err := oneOff.Start(r, RunOptions{Detach: false, OneOff: true, Extra: p.Args[1:]}); err != nil {
		result.fail(serviceError(service, err))
	}
	return result.code()
}

func cmdConfig(env *cmdEnv, p *parsedArgs) int {
	if len(p.Args) > 0 {
		return usageError(env.def, fmt.Errorf("unexpected argument: %s", p.Args[0]))
	}
	data, err := env.config.PrintableYAML()
	if err != nil {
		reportError(err)
		return exitFailure
	}
	fmt.Print(string(data))
	return exitOK
}
