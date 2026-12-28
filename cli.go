package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// Exit statuses.
const (
	exitOK      = 0
	exitFailure = 1
	exitUsage   = 2
)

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

// flagDef describes one command option.
type flagDef struct {
	Long  string // without dashes, e.g. "follow"
	Short string // single letter without dash, or ""
	Value string // metavar when the flag takes a value; "" for booleans
	Help  string
	// Count requires the value to be a non-negative integer.
	Count bool
}

// commandDef describes a subcommand: its usage, options and handler.
type commandDef struct {
	Name    string
	Aliases []string
	Args    string // positional usage, e.g. "[SERVICE...]"
	Summary string
	Details string
	Flags   []flagDef
	// StopAtPositional ends option parsing at the first positional argument,
	// so a trailing command (for exec/run) is passed through untouched.
	StopAtPositional bool
	// MinArgs is the number of positional arguments required, with
	// MinArgsError describing them; both are checked before config loads.
	MinArgs      int
	MinArgsError string
	// NoRuntime marks commands that never touch the container runtime.
	NoRuntime bool
	Run       func(env *cmdEnv, p *parsedArgs) int
}

// errHelp is returned by parseFlags when -h/--help is given.
var errHelp = errors.New("help requested")

// parsedArgs is the result of parsing a command's arguments.
type parsedArgs struct {
	values map[string][]string // keyed by flagDef.Long
	Args   []string
}

func (p *parsedArgs) Bool(name string) bool { return len(p.values[name]) > 0 }

// Strings returns every value given for a repeatable flag, in order.
func (p *parsedArgs) Strings(name string) []string { return p.values[name] }

// String returns the last value given for a flag.
func (p *parsedArgs) String(name string) (string, bool) {
	v := p.values[name]
	if len(v) == 0 {
		return "", false
	}
	return v[len(v)-1], true
}

// Count returns the value of a Count flag (validated by parseFlags), or 0 when
// the flag is absent.
func (p *parsedArgs) Count(name string) int {
	s, _ := p.String(name)
	n, _ := strconv.Atoi(s)
	return n
}

func (c *commandDef) lookup(long, short string) *flagDef {
	for i := range c.Flags {
		f := &c.Flags[i]
		if (long != "" && f.Long == long) || (short != "" && f.Short == short) {
			return f
		}
	}
	return nil
}

// parseFlags parses a command's arguments. It supports `--name value`,
// `--name=value`, `-n value`, `-nvalue`, clustered boolean short flags
// (`-fa`), and `--` to end option parsing.
func parseFlags(def *commandDef, args []string) (*parsedArgs, error) {
	p := &parsedArgs{values: map[string][]string{}}
	set := func(f *flagDef, value string) error {
		if f.Count {
			if n, err := strconv.Atoi(value); err != nil || n < 0 {
				return fmt.Errorf("option --%s requires a non-negative integer, got %q", f.Long, value)
			}
		}
		p.values[f.Long] = append(p.values[f.Long], value)
		return nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			p.Args = append(p.Args, args[i+1:]...)
			return p, nil
		case arg == "-h" || arg == "--help":
			return nil, errHelp
		case strings.HasPrefix(arg, "--"):
			name, value, hasValue := strings.Cut(arg[2:], "=")
			f := def.lookup(name, "")
			if f == nil {
				return nil, fmt.Errorf("unknown option: --%s", name)
			}
			if f.Value == "" {
				if hasValue {
					return nil, fmt.Errorf("option --%s does not take a value", name)
				}
				_ = set(f, "true")
				continue
			}
			if !hasValue {
				if i+1 >= len(args) {
					return nil, fmt.Errorf("option --%s requires a value", name)
				}
				i++
				value = args[i]
			}
			if err := set(f, value); err != nil {
				return nil, err
			}
		case strings.HasPrefix(arg, "-") && arg != "-":
			for j := 1; j < len(arg); j++ {
				short := arg[j : j+1]
				f := def.lookup("", short)
				if f == nil {
					return nil, fmt.Errorf("unknown option: -%s", short)
				}
				if f.Value == "" {
					_ = set(f, "true")
					continue
				}
				value := strings.TrimPrefix(arg[j+1:], "=")
				if value == "" {
					if i+1 >= len(args) {
						return nil, fmt.Errorf("option -%s requires a value", short)
					}
					i++
					value = args[i]
				}
				if err := set(f, value); err != nil {
					return nil, err
				}
				break
			}
		default:
			if def.StopAtPositional {
				p.Args = append(p.Args, args[i:]...)
				return p, nil
			}
			p.Args = append(p.Args, arg)
		}
	}
	return p, nil
}

// findCommand returns the command named name (or one of its aliases).
func findCommand(name string) *commandDef {
	for _, def := range commands {
		if def.Name == name {
			return def
		}
		for _, alias := range def.Aliases {
			if alias == name {
				return def
			}
		}
	}
	return nil
}

// usageError reports a usage problem for a command and returns exitUsage.
func usageError(def *commandDef, err error) int {
	fmt.Fprintf(os.Stderr, "container-compose %s: %v\n", def.Name, err)
	fmt.Fprintf(os.Stderr, "Run 'container-compose %s --help' for usage.\n", def.Name)
	return exitUsage
}

func printCommandHelp(w io.Writer, def *commandDef) {
	fmt.Fprintf(w, "Usage: container-compose %s", def.Name)
	if len(def.Flags) > 0 {
		fmt.Fprint(w, " [OPTIONS]")
	}
	if def.Args != "" {
		fmt.Fprint(w, " "+def.Args)
	}
	fmt.Fprintf(w, "\n\n%s\n", def.Summary)
	if def.Details != "" {
		fmt.Fprintf(w, "\n%s\n", def.Details)
	}
	if len(def.Aliases) > 0 {
		fmt.Fprintf(w, "\nAliases: %s\n", strings.Join(def.Aliases, ", "))
	}
	fmt.Fprintln(w, "\nOptions:")
	rows := [][2]string{}
	for _, f := range def.Flags {
		name := "    --" + f.Long
		if f.Short != "" {
			name = "-" + f.Short + ", --" + f.Long
		}
		if f.Value != "" {
			name += " " + f.Value
		}
		rows = append(rows, [2]string{name, f.Help})
	}
	rows = append(rows, [2]string{"-h, --help", "Show this help"})
	width := 0
	for _, row := range rows {
		width = max(width, len(row[0]))
	}
	for _, row := range rows {
		fmt.Fprintf(w, "  %-*s  %s\n", width, row[0], row[1])
	}
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `Usage: container-compose [OPTIONS] <COMMAND> [ARGS]

A lightweight Docker Compose alternative for Apple's container runtime.

Options:
  -f, --file <file>          Path to docker-compose.yml (default: docker-compose.yml)
  -p, --project-name <name>  Project name (default: compose file dir)
      --profile <name>       Activate a profile (can be specified multiple times)
  -h, --help                 Show this help message and exit
  -v, --version              Show version information and exit

Commands:
`)
	width := 0
	names := make([]string, len(commands))
	for i, def := range commands {
		names[i] = strings.Join(append([]string{def.Name}, def.Aliases...), ", ")
		width = max(width, len(names[i]))
	}
	for i, def := range commands {
		fmt.Fprintf(w, "  %-*s  %s\n", width, names[i], def.Summary)
	}
	fmt.Fprint(w, "\nRun 'container-compose <command> --help' for more information on a command.\n")
}

var recreateFlags = []flagDef{
	{Long: "force-recreate", Help: "Recreate containers even if their configuration is unchanged"},
	{Long: "no-recreate", Help: "Do not recreate containers whose configuration changed"},
	{Long: "remove-orphans", Help: "Remove containers for services no longer in the compose file"},
}

// commands is the command table. It is populated in init to avoid an
// initialization cycle (handlers refer back to the table via usage helpers).
var commands []*commandDef

func init() {
	commands = []*commandDef{
		{
			Name:    "up",
			Args:    "[SERVICE...]",
			Summary: "Create and start services, then attach to their logs",
			Details: "Containers whose configuration changed are recreated. Named services include\n" +
				"their dependencies. Without --detach, logs are streamed until Ctrl-C, which\n" +
				"stops the services.",
			Flags: append([]flagDef{
				{Long: "detach", Short: "d", Help: "Start services in the background and exit"},
			}, recreateFlags...),
			Run: cmdUp,
		},
		{
			Name:    "start",
			Args:    "[SERVICE...]",
			Summary: "Create and start services in the background",
			Details: "Like 'up --detach'. Named services include their dependencies.",
			Flags:   recreateFlags,
			Run:     cmdStart,
		},
		{
			Name:    "stop",
			Args:    "[SERVICE...]",
			Summary: "Stop services (all services unless names are given)",
			Run:     cmdStop,
		},
		{
			Name:    "restart",
			Args:    "[SERVICE...]",
			Summary: "Restart services, creating them if needed",
			Details: "Named services include their dependencies.",
			Run:     cmdRestart,
		},
		{
			Name:    "down",
			Args:    "[SERVICE...]",
			Summary: "Stop and remove service containers",
			Details: "Without service names, project networks are removed too.",
			Flags: []flagDef{
				{Long: "remove-orphans", Help: "Remove containers for services no longer in the compose file"},
				{Long: "volumes", Short: "v", Help: "Also remove project volumes"},
			},
			Run: cmdDown,
		},
		{
			Name:    "rm",
			Args:    "[SERVICE...]",
			Summary: "Remove stopped service containers",
			Flags:   []flagDef{{Long: "force", Short: "f", Help: "Stop running containers first"}},
			Run:     cmdRm,
		},
		{
			Name:    "status",
			Aliases: []string{"ps", "ls"},
			Summary: "Show service status as a table",
			Details: "Exits non-zero if any selected service is not running.",
			Flags:   []flagDef{{Long: "all", Short: "a", Help: "Include project containers for services no longer defined"}},
			Run:     cmdStatus,
		},
		{
			Name:    "logs",
			Args:    "[SERVICE...]",
			Summary: "Print or stream service logs",
			Details: "With more than one service, each line is prefixed with the service name.",
			Flags: []flagDef{
				{Long: "follow", Short: "f", Help: "Stream new log output"},
				{Long: "tail", Short: "n", Value: "N", Count: true, Help: "Show only the last N lines"},
			},
			Run: cmdLogs,
		},
		{
			Name:             "exec",
			Args:             "SERVICE COMMAND [ARG...]",
			Summary:          "Run a command in a running service container",
			StopAtPositional: true,
			MinArgs:          2,
			MinArgsError:     "requires a service and a command",
			Run:              cmdExec,
		},
		{
			Name:    "run",
			Args:    "SERVICE [COMMAND [ARG...]]",
			Summary: "Run a one-off command in a new, attached container",
			Details: "Options must come before the service name.",
			Flags: []flagDef{
				{Long: "volume", Short: "v", Value: "SRC:DST[:ro]", Help: "Add a mount (repeatable)"},
				{Long: "rm", Help: "Accepted for Docker Compose compatibility; one-off containers are always removed"},
			},
			StopAtPositional: true,
			MinArgs:          1,
			MinArgsError:     "requires a service",
			Run:              cmdRun,
		},
		{
			Name:    "pull",
			Args:    "[SERVICE...]",
			Summary: "Pull service images",
			Run:     cmdPull,
		},
		{
			Name:    "login",
			Args:    "[SERVICE...]",
			Summary: "Log in to the registries used by service images",
			Run:     cmdLogin,
		},
		{
			Name:      "config",
			Summary:   "Print the resolved configuration and exit",
			NoRuntime: true,
			Run:       cmdConfig,
		},
	}
}
