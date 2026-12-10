package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
)

// Version is set at build time via ldflags (e.g. -ldflags="-X main.Version=1.0.0").
// When built without ldflags it reports "dev".
var Version = "dev"

type globalOptions struct {
	File        string
	ProjectName string
	Profiles    []string
	Help        bool
	Version     bool
	Command     string
	Args        []string
}

// parseArgs parses global options that appear before the command. Everything
// from the first non-option argument onwards is returned as Command/Args, so
// per-command flags (e.g. `logs -f`) are left for the command to handle.
func parseArgs(args []string) (globalOptions, error) {
	opts := globalOptions{File: "docker-compose.yml"}

	for _, p := range strings.Split(os.Getenv("COMPOSE_PROFILES"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			opts.Profiles = append(opts.Profiles, p)
		}
	}

	i := 0
	for i < len(args) {
		arg := args[i]
		switch {
		case arg == "-h" || arg == "--help":
			opts.Help = true
			i++
		case arg == "-v" || arg == "--version":
			opts.Version = true
			i++
		case arg == "-f" || arg == "--file":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a value", arg)
			}
			opts.File = args[i+1]
			i += 2
		case strings.HasPrefix(arg, "--file="):
			opts.File = strings.TrimPrefix(arg, "--file=")
			i++
		case arg == "-p" || arg == "--project-name":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires a value", arg)
			}
			opts.ProjectName = args[i+1]
			i += 2
		case strings.HasPrefix(arg, "--project-name="):
			opts.ProjectName = strings.TrimPrefix(arg, "--project-name=")
			i++
		case arg == "--profile":
			if i+1 >= len(args) {
				return opts, fmt.Errorf("--profile requires a value")
			}
			opts.Profiles = append(opts.Profiles, args[i+1])
			i += 2
		case strings.HasPrefix(arg, "--profile="):
			opts.Profiles = append(opts.Profiles, strings.TrimPrefix(arg, "--profile="))
			i++
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown option: %s", arg)
		default:
			opts.Command = arg
			opts.Args = args[i+1:]
			return opts, nil
		}
	}
	return opts, nil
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
			for _, dep := range service.DependsOn {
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

func parseStartArgs(args []string) (startOptions, error) {
	var opts startOptions
	for _, arg := range args {
		switch arg {
		case "--force-recreate":
			opts.forceRecreate = true
		case "--no-recreate":
			opts.noRecreate = true
		case "--remove-orphans":
			opts.removeOrphans = true
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, fmt.Errorf("unknown option: %s", arg)
			}
			opts.names = append(opts.names, arg)
		}
	}
	if opts.forceRecreate && opts.noRecreate {
		return opts, fmt.Errorf("--force-recreate and --no-recreate are mutually exclusive")
	}
	return opts, nil
}

func cmdStart(config *Config, r Runner, profiles []string, args []string) int {
	opts, err := parseStartArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	services, err := selectedServices(config, opts.names, profiles, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	failed := false
	if err := config.EnsureNetworks(r); err != nil {
		log.Println("ERROR:", err)
		failed = true
	}
	if err := config.EnsureVolumes(r); err != nil {
		log.Println("ERROR:", err)
		failed = true
	}
	for _, service := range services {
		inspectData, err := service.Inspect(r)
		switch {
		case err == nil:
			recreate := opts.forceRecreate
			reason := "--force-recreate"
			if !recreate {
				changed, changeReason, cerr := service.NeedsRecreate(inspectData)
				if cerr != nil {
					log.Println("ERROR:", cerr)
					failed = true
					continue
				}
				if changed {
					if opts.noRecreate {
						log.Printf("Service %s needs recreation (%s), but --no-recreate was given\n", service.Name, changeReason)
					} else {
						recreate = true
						reason = changeReason
					}
				}
			}
			if recreate {
				log.Printf("Recreating service %s (%s)\n", service.Name, reason)
				if err := recreateService(r, service, inspectData); err != nil {
					log.Println("ERROR:", err)
					failed = true
				}
				continue
			}
			if inspectData.Status.State == "running" {
				log.Printf("Service %s is already running\n", service.Name)
				continue
			}
			log.Printf("Starting existing container %s\n", service.Name)
			if err := service.StartExisting(r); err != nil {
				log.Println("ERROR:", err)
				failed = true
			}
		case errors.Is(err, ErrContainerNotFound):
			log.Printf("Starting service %s\n", service.Name)
			if err := service.EnsureImage(r); err != nil {
				log.Println("ERROR:", err)
				failed = true
				continue
			}
			if err := service.Start(r, RunOptions{Detach: true}); err != nil {
				log.Println("ERROR:", err)
				failed = true
			}
		default:
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	if opts.removeOrphans {
		if err := removeOrphans(config, r); err != nil {
			return 1
		}
	}
	return 0
}

func removeOrphans(config *Config, r Runner) error {
	orphans, err := config.OrphanContainers(r)
	if err != nil {
		log.Println("ERROR:", err)
		return err
	}
	failed := false
	for _, orphan := range orphans {
		log.Printf("Removing orphan container %s (service %s)\n", orphan.Name, orphan.Service)
		if err := orphan.Remove(r); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("failed to remove one or more orphan containers")
	}
	return nil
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
			log.Println("ERROR:", err)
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

func cmdStatus(config *Config, r Runner, profiles []string, args []string) int {
	showAll := false
	for _, arg := range args {
		switch arg {
		case "-a", "--all":
			showAll = true
		default:
			fmt.Fprintf(os.Stderr, "unknown option: %s\n", arg)
			return 2
		}
	}

	rows, notRunning := buildStatusRows(config, r, profiles, showAll)
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSERVICE\tSTATUS\tIMAGE")
	for _, row := range rows {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", row.Name, row.Service, row.State, row.Image)
	}
	w.Flush()

	if notRunning {
		return 1
	}
	return 0
}

func cmdStop(config *Config, r Runner, names []string) int {
	services, err := selectionWithNames(config, names, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var stopErrors []string
	// Stop dependents before their dependencies.
	for i := len(services) - 1; i >= 0; i-- {
		service := services[i]
		log.Printf("Stopping service %s\n", service.Name)
		if err := service.Stop(r); err != nil {
			stopErrors = append(stopErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
		}
	}
	if len(stopErrors) > 0 {
		log.Println("--- Errors ---")
		for _, errMsg := range stopErrors {
			log.Println(errMsg)
		}
		return 1
	}
	return 0
}

type downOptions struct {
	names         []string
	removeOrphans bool
	volumes       bool
}

func parseDownArgs(args []string) (downOptions, error) {
	var opts downOptions
	for _, arg := range args {
		switch arg {
		case "--remove-orphans":
			opts.removeOrphans = true
		case "-v", "--volumes":
			opts.volumes = true
		default:
			if strings.HasPrefix(arg, "-") {
				return opts, fmt.Errorf("unknown option: %s", arg)
			}
			opts.names = append(opts.names, arg)
		}
	}
	return opts, nil
}

func cmdDown(config *Config, r Runner, args []string) int {
	opts, err := parseDownArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	services, err := selectionWithNames(config, opts.names, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var downErrors []string
	for i := len(services) - 1; i >= 0; i-- {
		service := services[i]
		inspectData, err := service.Inspect(r)
		if errors.Is(err, ErrContainerNotFound) {
			log.Printf("Service %s is not created\n", service.Name)
			continue
		}
		if err != nil {
			downErrors = append(downErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
			continue
		}
		if inspectData.Status.State == "running" {
			log.Printf("Stopping service %s\n", service.Name)
			if err := service.Stop(r); err != nil {
				downErrors = append(downErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
				continue
			}
		}
		log.Printf("Removing service %s\n", service.Name)
		if err := service.Remove(r); err != nil {
			downErrors = append(downErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
		}
	}
	if opts.removeOrphans {
		if err := removeOrphans(config, r); err != nil {
			downErrors = append(downErrors, err.Error())
		}
	}
	// Project-wide down also removes networks (and, with -v, volumes) that
	// this tool created for the project.
	if len(opts.names) == 0 {
		if err := config.RemoveNetworks(r); err != nil {
			downErrors = append(downErrors, err.Error())
		}
		if opts.volumes {
			if err := config.RemoveVolumes(r); err != nil {
				downErrors = append(downErrors, err.Error())
			}
		}
	}
	if len(downErrors) > 0 {
		log.Println("--- Errors ---")
		for _, errMsg := range downErrors {
			log.Println(errMsg)
		}
		return 1
	}
	return 0
}

func cmdRestart(config *Config, r Runner, names []string) int {
	services, err := selectionWithNames(config, names, true)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err := config.EnsureNetworks(r); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	if err := config.EnsureVolumes(r); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	failed := false
	for _, service := range services {
		log.Printf("Restarting service %s\n", service.Name)
		if err := service.RestartService(r); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func cmdRm(config *Config, r Runner, args []string) int {
	force := false
	var names []string
	for _, arg := range args {
		switch arg {
		case "-f", "--force":
			force = true
		default:
			names = append(names, arg)
		}
	}
	services, err := selectionWithNames(config, names, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var rmErrors []string
	for _, service := range services {
		inspectData, err := service.Inspect(r)
		if errors.Is(err, ErrContainerNotFound) {
			continue
		}
		if err != nil {
			rmErrors = append(rmErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
			continue
		}
		if inspectData.Status.State == "running" {
			if !force {
				rmErrors = append(rmErrors, fmt.Sprintf("Service %s is running; stop it first or use --force", service.Name))
				continue
			}
			if err := service.Stop(r); err != nil {
				rmErrors = append(rmErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
				continue
			}
		}
		log.Printf("Removing service %s\n", service.Name)
		if err := service.Remove(r); err != nil {
			rmErrors = append(rmErrors, fmt.Sprintf("Service %s: %s", service.Name, err))
		}
	}
	if len(rmErrors) > 0 {
		log.Println("--- Errors ---")
		for _, errMsg := range rmErrors {
			log.Println(errMsg)
		}
		return 1
	}
	return 0
}

func cmdPull(config *Config, r Runner, profiles, names []string) int {
	services, err := selectedServices(config, names, profiles, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	failed := false
	for _, service := range services {
		log.Printf("Pulling image for service %s (%s)\n", service.Name, service.Image)
		if err := service.Pull(r); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func cmdExec(config *Config, r Runner, args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "Usage: container-compose exec <service> <command> [args]")
		return 1
	}
	service, ok := config.Services[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown service: %s\n", args[0])
		return 1
	}
	if err := service.Exec(r, args[1:]); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	return 0
}

func cmdLogin(config *Config, r Runner, profiles, names []string) int {
	services, err := selectedServices(config, names, profiles, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	seen := map[string]bool{}
	failed := false
	for _, service := range services {
		host := registryHost(service.Image)
		if host == "" || seen[host] {
			continue
		}
		seen[host] = true
		log.Printf("Logging in to registry %s\n", host)
		if err := loginToRegistry(host); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func cmdLogs(config *Config, r Runner, profiles, names []string, follow bool, tail int) int {
	services, err := selectedServices(config, names, profiles, false)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if follow && len(services) > 1 {
		// Stream every service concurrently so -f is not blocked on the first.
		var wg sync.WaitGroup
		var mu sync.Mutex
		failed := false
		for _, service := range services {
			wg.Add(1)
			go func(s *Service) {
				defer wg.Done()
				if err := s.Logs(r, true, tail); err != nil {
					mu.Lock()
					failed = true
					log.Println("ERROR:", err)
					mu.Unlock()
				}
			}(service)
		}
		wg.Wait()
		if failed {
			return 1
		}
		return 0
	}

	failed := false
	for _, service := range services {
		if err := service.Logs(r, follow, tail); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

// parseRunArgs splits `run` arguments into extra volumes and the service and
// command that follow them. `--rm` is accepted for Docker Compose
// compatibility: one-off containers are always removed.
func parseRunArgs(args []string) (volumes, rest []string, err error) {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		arg := args[0]
		args = args[1:]
		switch {
		case arg == "--rm":
		case arg == "-v" || arg == "--volume":
			if len(args) == 0 {
				return nil, nil, fmt.Errorf("%s requires a value", arg)
			}
			volumes = append(volumes, args[0])
			args = args[1:]
		case strings.HasPrefix(arg, "--volume="):
			volumes = append(volumes, strings.TrimPrefix(arg, "--volume="))
		default:
			return nil, nil, fmt.Errorf("unknown run option: %s", arg)
		}
	}
	return volumes, args, nil
}

func cmdRun(config *Config, r Runner, args []string) int {
	volumes, args, err := parseRunArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "Usage: container-compose run [--rm] [-v SRC:DST[:ro]]... <service> [args]")
		return 1
	}
	service, ok := config.Services[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown service: %s\n", args[0])
		return 1
	}
	if err := config.EnsureNetworks(r); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	if err := config.EnsureVolumes(r); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	if err := service.EnsureImage(r); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	// Use a distinct, one-off container name so an attached `run` does not
	// clobber the service's long-lived container.
	oneOff := *service
	oneOff.Name = fmt.Sprintf("%s-run-%d", service.Name, os.Getpid())
	oneOff.Volumes = append(append([]string(nil), service.Volumes...), volumes...)
	log.Printf("Running service %s\n", service.Name)
	if err := oneOff.Start(r, RunOptions{Detach: false, OneOff: true, Extra: args[1:]}); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	return 0
}

func cmdConfig(config *Config) int {
	data, err := config.PrintableYAML()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Print(string(data))
	return 0
}

func printUsage() {
	fmt.Print(`Usage: container-compose [OPTIONS] <COMMAND> [ARGS]

A lightweight Docker Compose alternative for Apple's container runtime.

Options:
  -f, --file <file>         Path to docker-compose.yml (default: docker-compose.yml)
  -p, --project-name <name> Project name (default: compose file dir)
  --profile <name>          Activate a profile (can be specified multiple times)
  -h, --help                Show this help message and exit
  -v, --version             Show version information and exit

Commands:
  up [services...]     Create/start services, recreating changed containers
  start [services...]  Start services, creating containers if needed
  stop [services...]   Stop services
  restart [services...] Restart services (creating them if needed)
  down [--remove-orphans] [-v] [services...]  Stop and remove service containers
  rm [-f] [services...] Remove stopped service containers
  status, ps, ls [-a]  Show service status as a table (-a includes orphans)
  logs [services...]   Print or stream logs (-f to follow, -n N for tail)
  exec <service> <cmd> Run a command in a running service container
  run [--rm] [-v SRC:DST] <service> [cmd]  Run a one-off command for a service (attached)
  pull [services...]   Pull service images
  login [services...]  Log in to the registries used by service images
  config               Print the resolved configuration and exit

'start' and 'restart' include the dependencies of explicitly named services.
'stop', 'down', and 'rm' operate on all services unless names are given.
'up'/'start' recreate containers whose configuration changed; pass
'--force-recreate' or '--no-recreate' to control this. Use '--remove-orphans'
to remove containers for services no longer defined in the compose file.
'down' also removes project networks; pass '-v' to remove project volumes.

Run 'container-compose <command> --help' for more information on a command.
` + "\n")
}

func run(args []string, r Runner) int {
	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if opts.Help {
		printUsage()
		return 0
	}
	if opts.Version {
		fmt.Printf("container-compose version %s\n", Version)
		return 0
	}
	if opts.Command == "" {
		printUsage()
		return 1
	}

	config, err := getConfig(opts.File, opts.ProjectName)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, warning := range config.Warnings() {
		log.Println("WARNING:", warning)
	}

	// `config` is the only command that does not need the runtime.
	if opts.Command == "config" {
		return cmdConfig(config)
	}

	if err := ensureRuntime(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	// Run the version check concurrently with the command so it does not add
	// latency; print any notice once the command finishes.
	noticeCh := make(chan string, 1)
	go func() { noticeCh <- versionCheck(r) }()
	code := dispatchCommand(config, r, opts)
	if notice := <-noticeCh; notice != "" {
		fmt.Fprintln(os.Stderr, notice)
	}
	return code
}

func dispatchCommand(config *Config, r Runner, opts globalOptions) int {
	switch opts.Command {
	case "up", "start":
		return cmdStart(config, r, opts.Profiles, opts.Args)
	case "stop":
		return cmdStop(config, r, opts.Args)
	case "down":
		return cmdDown(config, r, opts.Args)
	case "restart":
		return cmdRestart(config, r, opts.Args)
	case "rm":
		return cmdRm(config, r, opts.Args)
	case "pull":
		return cmdPull(config, r, opts.Profiles, opts.Args)
	case "login":
		return cmdLogin(config, r, opts.Profiles, opts.Args)
	case "status", "ps", "ls":
		return cmdStatus(config, r, opts.Profiles, opts.Args)
	case "logs":
		var names []string
		follow := false
		tail := 0
		for i := 0; i < len(opts.Args); i++ {
			switch opts.Args[i] {
			case "-f", "--follow":
				follow = true
			case "-n":
				if i+1 < len(opts.Args) {
					fmt.Sscanf(opts.Args[i+1], "%d", &tail)
					i++
				}
			default:
				names = append(names, opts.Args[i])
			}
		}
		return cmdLogs(config, r, opts.Profiles, names, follow, tail)
	case "exec":
		return cmdExec(config, r, opts.Args)
	case "run":
		return cmdRun(config, r, opts.Args)
	default:
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n", opts.Command)
		printUsage()
		return 2
	}
}

func main() {
	os.Exit(run(os.Args[1:], execRunner{}))
}
