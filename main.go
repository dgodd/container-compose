package main

import (
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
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

// selectedServices returns the services named on the command line, or every
// service enabled by the active profiles when no names are given.
func selectedServices(config *Config, names, activeProfiles []string) ([]*Service, error) {
	if len(names) == 0 {
		return servicesByProfile(config, activeProfiles), nil
	}
	var services []*Service
	for _, name := range names {
		svc, ok := config.Services[name]
		if !ok {
			return nil, fmt.Errorf("unknown service: %s", name)
		}
		services = append(services, svc)
	}
	return services, nil
}

func cmdStart(config *Config, r Runner, profiles, names []string) int {
	services, err := selectedServices(config, names, profiles)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	var alerts []string
	failed := false
	for _, service := range services {
		inspectData, err := service.Inspect(r)
		switch {
		case err == nil:
			if ref := inspectData.Configuration.Image.Reference; ref != "" && imageDiffers(service.Image, ref) {
				alert := fmt.Sprintf("WARNING: Service %s is using image %s but docker-compose.yml specifies %s",
					service.Name, ref, service.Image)
				log.Println(alert)
				alerts = append(alerts, alert)
			}
			if inspectData.Status == "running" {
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
			if err := service.Start(r, true, nil); err != nil {
				log.Println("ERROR:", err)
				failed = true
			}
		default:
			log.Println("ERROR:", err)
			failed = true
		}
	}

	if len(alerts) > 0 {
		log.Println("--- Image version alerts ---")
		for _, alert := range alerts {
			log.Println(alert)
		}
	}
	if failed {
		return 1
	}
	return 0
}

func cmdStatus(config *Config, r Runner, profiles []string) int {
	notRunning := false
	for _, service := range servicesByProfile(config, profiles) {
		inspectData, err := service.Inspect(r)
		switch {
		case errors.Is(err, ErrContainerNotFound):
			availability := "not pulled"
			if imageAvailable(r, service.Image) {
				availability = "available"
			}
			log.Printf("Service %s: not created (image %s %s)\n", service.Name, service.Image, availability)
			notRunning = true
		case err != nil:
			log.Printf("Service %s: error: %v\n", service.Name, err)
			notRunning = true
		default:
			log.Printf("Service %s: %s\n", service.Name, inspectData.Status)
			if inspectData.Status != "running" {
				notRunning = true
			}
		}
	}
	if notRunning {
		return 1
	}
	return 0
}

func cmdStop(config *Config, r Runner, profiles, names []string) int {
	services, err := selectedServices(config, names, profiles)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var stopErrors []string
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

func cmdLogs(config *Config, r Runner, profiles, names []string, follow bool, tail int) int {
	services, err := selectedServices(config, names, profiles)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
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

func cmdRun(config *Config, r Runner, args []string) int {
	if len(args) < 1 {
		fmt.Fprintln(os.Stderr, "Usage: container-compose run <service> [args]")
		return 1
	}
	service, ok := config.Services[args[0]]
	if !ok {
		fmt.Fprintf(os.Stderr, "Unknown service: %s\n", args[0])
		return 1
	}
	// Use a distinct, one-off container name so an attached `run` does not
	// clobber the service's long-lived container.
	oneOff := *service
	oneOff.Name = fmt.Sprintf("%s-run-%d", service.Name, os.Getpid())
	log.Printf("Running service %s\n", service.Name)
	if err := oneOff.Start(r, false, args[1:]); err != nil {
		log.Println("ERROR:", err)
		return 1
	}
	return 0
}

func printUsage() {
	fmt.Print(`Usage: container-compose [OPTIONS] <COMMAND> [ARGS]

A lightweight Docker Compose alternative for Apple's container runtime.

Options:
  -f, --file <file>        Path to docker-compose.yml (default: docker-compose.yml)
  -p, --project-name <name>  Project name (default: compose file dir)
  --profile <name>         Activate a profile (can be specified multiple times)
  -h, --help               Show this help message and exit
  -v, --version            Show version information and exit

Commands:
  start [services...]  Start services (creates containers if needed).
                       Defaults to all services, filtered by active profiles.
  stop [services...]  Stop services
  status, ps, ls      Show status of all services
  logs [options]      Print or stream logs from services
  run <service>       Run a single service command (attached)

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
	if err := ensureRuntime(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	switch opts.Command {
	case "start":
		return cmdStart(config, r, opts.Profiles, opts.Args)
	case "status", "ps", "ls":
		return cmdStatus(config, r, opts.Profiles)
	case "stop":
		return cmdStop(config, r, opts.Profiles, opts.Args)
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
