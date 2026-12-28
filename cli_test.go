package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var testDef = &commandDef{
	Name: "test",
	Flags: []flagDef{
		{Long: "follow", Short: "f"},
		{Long: "all", Short: "a"},
		{Long: "tail", Short: "n", Value: "N", Count: true},
	},
}

func TestParseFlags(t *testing.T) {
	cases := []struct {
		name   string
		args   []string
		follow bool
		all    bool
		tail   string
		rest   []string
	}{
		{name: "long", args: []string{"--follow", "web"}, follow: true, rest: []string{"web"}},
		{name: "interspersed", args: []string{"web", "-f", "db"}, follow: true, rest: []string{"web", "db"}},
		{name: "long value", args: []string{"--tail", "5"}, tail: "5"},
		{name: "long equals", args: []string{"--tail=5"}, tail: "5"},
		{name: "short value", args: []string{"-n", "5"}, tail: "5"},
		{name: "short attached", args: []string{"-n5"}, tail: "5"},
		{name: "short equals", args: []string{"-n=5"}, tail: "5"},
		{name: "cluster", args: []string{"-fa"}, follow: true, all: true},
		{name: "cluster with value", args: []string{"-fn", "3"}, follow: true, tail: "3"},
		{name: "last value wins", args: []string{"-n", "1", "-n", "2"}, tail: "2"},
		{name: "double dash", args: []string{"--", "-f"}, rest: []string{"-f"}},
		{name: "lone dash is positional", args: []string{"-"}, rest: []string{"-"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, err := parseFlags(testDef, tc.args)
			if err != nil {
				t.Fatalf("parseFlags: %v", err)
			}
			tail, _ := p.String("tail")
			if p.Bool("follow") != tc.follow || p.Bool("all") != tc.all || tail != tc.tail {
				t.Fatalf("follow=%v all=%v tail=%q", p.Bool("follow"), p.Bool("all"), tail)
			}
			if !reflect.DeepEqual(p.Args, tc.rest) {
				t.Fatalf("args = %v, want %v", p.Args, tc.rest)
			}
		})
	}
}

func TestParseFlagsErrors(t *testing.T) {
	for _, args := range [][]string{
		{"--bogus"},
		{"-x"},
		{"-n"},
		{"--tail"},
		{"--follow=yes"},
		{"-fx"},
	} {
		if _, err := parseFlags(testDef, args); err == nil || errors.Is(err, errHelp) {
			t.Errorf("parseFlags(%v): expected an error, got %v", args, err)
		}
	}
	for _, args := range [][]string{{"-h"}, {"web", "--help"}} {
		if _, err := parseFlags(testDef, args); !errors.Is(err, errHelp) {
			t.Errorf("parseFlags(%v) = %v, want errHelp", args, err)
		}
	}
}

func TestParseFlagsStopAtPositional(t *testing.T) {
	def := &commandDef{Name: "exec", StopAtPositional: true}
	p, err := parseFlags(def, []string{"web", "ls", "-la", "--help"})
	if err != nil {
		t.Fatalf("parseFlags: %v", err)
	}
	if want := []string{"web", "ls", "-la", "--help"}; !reflect.DeepEqual(p.Args, want) {
		t.Fatalf("args = %v, want %v", p.Args, want)
	}
}

func TestCountFlags(t *testing.T) {
	for _, args := range [][]string{{"-n", "abc"}, {"-n", "-1"}, {"--tail=1.5"}, {"-nx"}} {
		if _, err := parseFlags(testDef, args); err == nil {
			t.Errorf("parseFlags(%v): expected an error", args)
		}
	}
	p, _ := parseFlags(testDef, []string{"-n7"})
	if n := p.Count("tail"); n != 7 {
		t.Fatalf("Count = %d, want 7", n)
	}
	p, _ = parseFlags(testDef, nil)
	if n := p.Count("tail"); n != 0 {
		t.Fatalf("absent Count = %d, want 0", n)
	}
}

func TestUsageErrorBeforeConfig(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yml")
	if code := run([]string{"-f", missing, "logs", "-n", "x"}, &fakeRunner{}); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
}

func TestCommandHelpNeedsNoComposeFile(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yml")
	for _, def := range commands {
		r := &fakeRunner{}
		if code := run([]string{"-f", missing, def.Name, "--help"}, r); code != exitOK {
			t.Errorf("%s --help exit = %d, want 0", def.Name, code)
		}
		if len(r.outputCalls)+len(r.runCalls) != 0 {
			t.Errorf("%s --help touched the runtime", def.Name)
		}
	}
}

func TestUnknownCommandIsCheckedBeforeConfig(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.yml")
	if code := run([]string{"-f", missing, "bogus"}, &fakeRunner{}); code != exitUsage {
		t.Fatalf("exit = %d, want %d", code, exitUsage)
	}
}

func TestUsageErrors(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	for _, args := range [][]string{
		{"up", "--bogus"},
		{"up", "--force-recreate", "--no-recreate"},
		{"logs", "-n", "abc"},
		{"logs", "nope"},
		{"exec", "web"},
		{"exec", "nope", "ls"},
		{"run"},
		{"run", "nope"},
		{"status", "extra"},
		{"stop", "nope"},
	} {
		r := runtimeRunner(nil)
		if code := run(append([]string{"-f", path}, args...), r); code != exitUsage {
			t.Errorf("%v exit = %d, want %d", args, code, exitUsage)
		}
	}
}

func TestPrintUsageListsCommands(t *testing.T) {
	var b bytes.Buffer
	printUsage(&b)
	for _, def := range commands {
		if !strings.Contains(b.String(), "  "+def.Name) {
			t.Errorf("usage is missing %s", def.Name)
		}
	}
	b.Reset()
	printCommandHelp(&b, findCommand("ps"))
	if !strings.Contains(b.String(), "-a, --all") || !strings.Contains(b.String(), "container-compose status") {
		t.Errorf("unexpected status help:\n%s", b.String())
	}
}
