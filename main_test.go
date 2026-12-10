package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseArgsGlobalFlagsBeforeCommand(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	opts, err := parseArgs([]string{"-f", "foo.yml", "--profile", "dev", "run", "db", "bash"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if opts.File != "foo.yml" {
		t.Fatalf("file = %q, want foo.yml", opts.File)
	}
	if !reflect.DeepEqual(opts.Profiles, []string{"dev"}) {
		t.Fatalf("profiles = %v, want [dev]", opts.Profiles)
	}
	if opts.Command != "run" {
		t.Fatalf("command = %q, want run", opts.Command)
	}
	if !reflect.DeepEqual(opts.Args, []string{"db", "bash"}) {
		t.Fatalf("args = %v, want [db bash]", opts.Args)
	}
}

func TestParseArgsEqualsSyntax(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	opts, err := parseArgs([]string{"--file=foo.yml", "--profile=dev", "status"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if opts.File != "foo.yml" || !reflect.DeepEqual(opts.Profiles, []string{"dev"}) || opts.Command != "status" {
		t.Fatalf("unexpected parse: %+v", opts)
	}
}

func TestParseArgsProfilesFromEnv(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "a, b ,,c")
	opts, err := parseArgs([]string{"status"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if !reflect.DeepEqual(opts.Profiles, []string{"a", "b", "c"}) {
		t.Fatalf("profiles = %v, want [a b c]", opts.Profiles)
	}
}

func TestParseArgsUnknownOption(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	if _, err := parseArgs([]string{"--nope", "status"}); err == nil {
		t.Fatal("expected error for unknown option")
	}
}

func TestParseArgsProjectName(t *testing.T) {
	t.Setenv("COMPOSE_PROFILES", "")
	opts, err := parseArgs([]string{"-p", "Foo Bar", "status"})
	if err != nil {
		t.Fatalf("parseArgs: %v", err)
	}
	if opts.ProjectName != "Foo Bar" {
		t.Fatalf("project name = %q, want Foo Bar", opts.ProjectName)
	}
}

func writeCompose(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestRunStatusWithGlobalFlags verifies that global flags before the command
// are parsed correctly (the old code read os.Args directly).
func TestRunStatusWithGlobalFlags(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "system" {
			return []byte(`{"status":"running"}`), nil
		}
		return nil, ErrContainerNotFound
	}}

	code := run([]string{"-f", path, "status"}, r)
	if code != 1 {
		t.Fatalf("status exit = %d, want 1 for a not-created service", code)
	}

	found := false
	for _, call := range r.outputCalls {
		if len(call) >= 2 && call[0] == "inspect" {
			found = true
		}
	}
	if !found {
		t.Fatal("expected an inspect call for the service")
	}
}

// TestRunOneOffWithGlobalFlags ensures `run <service>` resolves the right
// service even when -f precedes the command.
func TestRunOneOffWithGlobalFlags(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return []byte(`{"status":"running"}`), nil
	}}

	code := run([]string{"-f", path, "run", "web", "echo", "hi"}, r)
	if code != 0 {
		t.Fatalf("run exit = %d, want 0", code)
	}
	if len(r.runStderrCalls) != 1 {
		t.Fatalf("expected 1 run call, got %d: %v", len(r.runStderrCalls), r.runStderrCalls)
	}
	args := r.runStderrCalls[0]
	if !hasSubsequence(args, []string{"nginx:1", "echo", "hi"}) {
		t.Fatalf("run args %v missing image/command", args)
	}
	joined := strings.Join(args, " ")
	if !strings.Contains(joined, "web-run-") {
		t.Fatalf("expected a distinct one-off container name, got %v", args)
	}
}

func TestSelectedServicesIncludesDependencies(t *testing.T) {
	config := &Config{Services: map[string]*Service{
		"a": {Key: "a"},
		"b": {Key: "b", DependsOn: DependsOn{"a"}},
		"c": {Key: "c", DependsOn: DependsOn{"b"}},
	}}

	got, err := selectedServices(config, []string{"c"}, nil, true)
	if err != nil {
		t.Fatalf("selectedServices: %v", err)
	}
	var keys []string
	for _, svc := range got {
		keys = append(keys, svc.Key)
	}
	if want := []string{"a", "b", "c"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("got %v, want %v", keys, want)
	}

	// Without dependency expansion only the named service is selected.
	got, err = selectedServices(config, []string{"c"}, nil, false)
	if err != nil {
		t.Fatalf("selectedServices: %v", err)
	}
	if len(got) != 1 || got[0].Key != "c" {
		t.Fatalf("expected only c, got %v", got)
	}
}

func TestDownStopsAndRemoves(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "system" {
			return []byte(`{"status":"running"}`), nil
		}
		return []byte(`[{"status":{"state":"running"}}]`), nil
	}}

	if code := run([]string{"-f", path, "down"}, r); code != 0 {
		t.Fatalf("down exit = %d, want 0", code)
	}
	if len(r.runCalls) != 2 {
		t.Fatalf("expected stop and delete, got %v", r.runCalls)
	}
	if r.runCalls[0][0] != "stop" || r.runCalls[1][0] != "delete" {
		t.Fatalf("unexpected down calls: %v", r.runCalls)
	}
}

func TestConfigCommandSkipsRuntime(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		t.Errorf("config should not call the runtime, got %v", args)
		return nil, nil
	}}

	if code := run([]string{"-f", path, "config"}, r); code != 0 {
		t.Fatalf("config exit = %d, want 0", code)
	}
	if len(r.outputCalls) != 0 {
		t.Fatalf("expected no runtime calls, got %v", r.outputCalls)
	}
}

func TestParseStartArgs(t *testing.T) {
	opts, err := parseStartArgs([]string{"web", "--force-recreate"})
	if err != nil {
		t.Fatalf("parseStartArgs: %v", err)
	}
	if !opts.forceRecreate || len(opts.names) != 1 || opts.names[0] != "web" {
		t.Fatalf("unexpected options: %+v", opts)
	}
	opts, err = parseStartArgs([]string{"--remove-orphans"})
	if err != nil || !opts.removeOrphans {
		t.Fatalf("expected --remove-orphans to be parsed: %+v err=%v", opts, err)
	}
	if _, err := parseStartArgs([]string{"--force-recreate", "--no-recreate"}); err == nil {
		t.Fatal("expected an error for mutually exclusive recreate flags")
	}
	if _, err := parseStartArgs([]string{"--bogus"}); err == nil {
		t.Fatal("expected an error for an unknown option")
	}
}

func upRunner(inspectJSON string) *fakeRunner {
	return &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "system" {
			return []byte(`{"status":"running"}`), nil
		}
		if len(args) > 0 && args[0] == "inspect" {
			return []byte(inspectJSON), nil
		}
		return []byte(`[]`), nil
	}}
}

func TestUpRecreatesChangedContainer(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	inspectJSON := `[{"configuration":{"image":{"reference":"nginx:1"},"labels":{"com.dgodd.container-compose.config-hash":"stale"}},"status":{"state":"running"}}]`
	r := upRunner(inspectJSON)

	if code := run([]string{"-f", path, "up"}, r); code != 0 {
		t.Fatalf("up exit = %d, want 0", code)
	}
	if len(r.runCalls) != 2 || r.runCalls[0][0] != "stop" || r.runCalls[1][0] != "delete" {
		t.Fatalf("expected stop+delete, got %v", r.runCalls)
	}
	if len(r.runStderrCalls) != 1 || r.runStderrCalls[0][0] != "run" {
		t.Fatalf("expected a create run, got %v", r.runStderrCalls)
	}
}

func TestUpNoRecreateLeavesChangedContainer(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	inspectJSON := `[{"configuration":{"image":{"reference":"nginx:1"},"labels":{"com.dgodd.container-compose.config-hash":"stale"}},"status":{"state":"running"}}]`
	r := upRunner(inspectJSON)

	if code := run([]string{"-f", path, "up", "--no-recreate"}, r); code != 0 {
		t.Fatalf("up exit = %d, want 0", code)
	}
	if len(r.runCalls) != 0 || len(r.runStderrCalls) != 0 {
		t.Fatalf("expected no container changes, got run=%v stderr=%v", r.runCalls, r.runStderrCalls)
	}
}

func TestUpForceRecreate(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	inspectJSON := `[{"configuration":{"image":{"reference":"nginx:1"}},"status":{"state":"running"}}]`
	r := upRunner(inspectJSON)

	if code := run([]string{"-f", path, "up", "--force-recreate"}, r); code != 0 {
		t.Fatalf("up exit = %d, want 0", code)
	}
	if len(r.runCalls) != 2 || r.runCalls[0][0] != "stop" || r.runCalls[1][0] != "delete" {
		t.Fatalf("expected stop+delete, got %v", r.runCalls)
	}
}

func TestParseDownArgs(t *testing.T) {
	opts, err := parseDownArgs([]string{"--remove-orphans", "web"})
	if err != nil {
		t.Fatalf("parseDownArgs: %v", err)
	}
	if !opts.removeOrphans || len(opts.names) != 1 || opts.names[0] != "web" {
		t.Fatalf("unexpected options: %+v", opts)
	}
	opts, err = parseDownArgs([]string{"-v", "--remove-orphans"})
	if err != nil || !opts.volumes || !opts.removeOrphans {
		t.Fatalf("expected -v to be parsed: %+v err=%v", opts, err)
	}
	if _, err := parseDownArgs([]string{"--bogus"}); err == nil {
		t.Fatal("expected an error for an unknown option")
	}
}

func TestBuildStatusRows(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	config, err := getConfig(path, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	r := upRunner(`[{"configuration":{"image":{"reference":"nginx:1"}},"status":{"state":"running"}}]`)

	rows, notRunning := buildStatusRows(config, r, nil, false)
	if len(rows) != 1 || rows[0].Service != "web" || rows[0].State != "running" || notRunning {
		t.Fatalf("unexpected rows %+v notRunning=%v", rows, notRunning)
	}
}

func projectListJSON(project string) string {
	return `[` +
		`{"configuration":{"id":"` + project + `-web","labels":{"com.dgodd.container-compose.project":"` + project + `","com.dgodd.container-compose.service":"web"},"image":{"reference":"nginx:1"}},"status":{"state":"running"}},` +
		`{"configuration":{"id":"` + project + `-old","labels":{"com.dgodd.container-compose.project":"` + project + `","com.dgodd.container-compose.service":"old"},"image":{"reference":"busybox:1"}},"status":{"state":"exited"}}` +
		`]`
}

func TestBuildStatusRowsAllIncludesOrphans(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	config, err := getConfig(path, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		switch args[0] {
		case "system":
			return []byte(`{"status":"running"}`), nil
		case "inspect":
			return []byte(`[{"configuration":{"image":{"reference":"nginx:1"}},"status":{"state":"running"}}]`), nil
		case "list":
			return []byte(projectListJSON(config.Name)), nil
		}
		return []byte(`[]`), nil
	}}

	rows, _ := buildStatusRows(config, r, nil, true)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2: %+v", len(rows), rows)
	}
	foundOrphan := false
	for _, row := range rows {
		if row.Service == "old" {
			foundOrphan = true
		}
	}
	if !foundOrphan {
		t.Fatalf("expected the orphan row, got %+v", rows)
	}
}

func TestStartRemovesOrphans(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	config, err := getConfig(path, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		switch args[0] {
		case "system":
			return []byte(`{"status":"running"}`), nil
		case "inspect":
			return nil, ErrContainerNotFound
		case "list":
			return []byte(projectListJSON(config.Name)), nil
		}
		return []byte(`[]`), nil
	}}

	if code := run([]string{"-f", path, "up", "--remove-orphans"}, r); code != 0 {
		t.Fatalf("up exit = %d, want 0", code)
	}
	found := false
	for _, call := range r.runCalls {
		if len(call) == 2 && call[0] == "delete" && call[1] == config.Name+"-old" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the orphan to be deleted, got %v", r.runCalls)
	}
}

func TestDownRemovesManagedResources(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	config, err := getConfig(path, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	networkName := config.Name + "_backend"
	volumeName := config.Name + "_dbdata"
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		switch args[0] {
		case "system":
			return []byte(`{"status":"running"}`), nil
		case "inspect":
			return nil, ErrContainerNotFound
		case "network":
			return []byte(`[{"id":"` + networkName + `","configuration":{"name":"` + networkName + `","labels":{"com.dgodd.container-compose.project":"` + config.Name + `"}}}]`), nil
		case "volume":
			return []byte(`[{"id":"` + volumeName + `","configuration":{"name":"` + volumeName + `","labels":{"com.dgodd.container-compose.project":"` + config.Name + `"}}}]`), nil
		}
		return []byte(`[]`), nil
	}}

	if code := run([]string{"-f", path, "down", "-v"}, r); code != 0 {
		t.Fatalf("down exit = %d, want 0", code)
	}
	foundNetwork, foundVolume := false, false
	for _, call := range r.runCalls {
		if reflect.DeepEqual(call, []string{"network", "delete", networkName}) {
			foundNetwork = true
		}
		if reflect.DeepEqual(call, []string{"volume", "delete", volumeName}) {
			foundVolume = true
		}
	}
	if !foundNetwork || !foundVolume {
		t.Fatalf("expected network and volume deletion, got %v", r.runCalls)
	}
}

// TestRunAcceptsDockerComposeOptions covers `run --rm -v SRC:DST <service>`,
// which scripts written for `docker compose run` pass.
func TestRunAcceptsDockerComposeOptions(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n    volumes:\n      - ./:/app\n")
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return []byte(`{"status":"running"}`), nil
	}}

	code := run([]string{"-f", path, "run", "--rm", "-v", "/srv/a:/a", "--volume", "/srv/b:/b:ro", "--volume=/srv/c:/c", "web", "echo"}, r)
	if code != 0 {
		t.Fatalf("run exit = %d, want 0", code)
	}
	if len(r.runStderrCalls) != 1 {
		t.Fatalf("expected 1 run call, got %d: %v", len(r.runStderrCalls), r.runStderrCalls)
	}
	args := r.runStderrCalls[0]
	for _, want := range [][]string{
		{"--mount", "type=bind,source=" + filepath.Dir(path) + ",target=/app"},
		{"--mount", "type=bind,source=/srv/a,target=/a"},
		{"--mount", "type=bind,source=/srv/b,target=/b,readonly"},
		{"--mount", "type=bind,source=/srv/c,target=/c"},
		{"nginx:1", "echo"},
	} {
		if !hasSubsequence(args, want) {
			t.Errorf("run args %v missing %v", args, want)
		}
	}
}

func TestRunRejectsBadOptions(t *testing.T) {
	path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n")
	for _, args := range [][]string{
		{"run", "--detach", "web"},
		{"run", "-v"},
		{"run", "--rm"},
	} {
		r := &fakeRunner{}
		if code := run(append([]string{"-f", path}, args...), r); code != 1 {
			t.Errorf("%v: exit = %d, want 1", args, code)
		}
		if len(r.runStderrCalls) != 0 {
			t.Errorf("%v: unexpected container run %v", args, r.runStderrCalls)
		}
	}
}
