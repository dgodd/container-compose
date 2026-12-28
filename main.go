package main

import (
	"errors"
	"fmt"
	"log"
	"os"
)

// Version is set at build time via ldflags (e.g. -ldflags="-X main.Version=1.0.0").
// When built without ldflags it reports "dev".
var Version = "dev"

func run(args []string, r Runner) int {
	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return exitUsage
	}
	if opts.Help {
		printUsage(os.Stdout)
		return exitOK
	}
	if opts.Version {
		fmt.Printf("container-compose version %s\n", Version)
		return exitOK
	}
	if opts.Command == "" {
		printUsage(os.Stderr)
		return exitUsage
	}

	// Validate the command and its options before reading the compose file,
	// so typos and --help work anywhere.
	def := findCommand(opts.Command)
	if def == nil {
		fmt.Fprintf(os.Stderr, "Unknown command: %s\n\n", opts.Command)
		printUsage(os.Stderr)
		return exitUsage
	}
	parsed, err := parseFlags(def, opts.Args)
	if errors.Is(err, errHelp) {
		printCommandHelp(os.Stdout, def)
		return exitOK
	}
	if err != nil {
		return usageError(def, err)
	}
	if len(parsed.Args) < def.MinArgs {
		return usageError(def, errors.New(def.MinArgsError))
	}

	config, err := getConfig(opts.File, opts.ProjectName)
	if err != nil {
		reportError(err)
		return exitFailure
	}
	for _, warning := range config.Warnings() {
		log.Println("WARNING:", warning)
	}
	env := &cmdEnv{config: config, r: r, profiles: opts.Profiles, def: def}
	if def.NoRuntime {
		return def.Run(env, parsed)
	}

	if err := ensureRuntime(r); err != nil {
		reportError(err)
		return exitFailure
	}

	// Run the version check concurrently with the command so it does not add
	// latency; print any notice once the command finishes.
	noticeCh := make(chan string, 1)
	go func() { noticeCh <- versionCheck(r) }()
	code := def.Run(env, parsed)
	if notice := <-noticeCh; notice != "" {
		fmt.Fprintln(os.Stderr, notice)
	}
	return code
}

func main() {
	stop := handleSignals()
	code := run(os.Args[1:], execRunner{})
	stop()
	os.Exit(code)
}
