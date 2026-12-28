package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestEnvironmentForms(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  Environment
	}{
		{
			name:  "array",
			input: "environment: [A=1, B=2]",
			want:  Environment{"A=1", "B=2"},
		},
		{
			name:  "mapping is sorted and stringified",
			input: "environment:\n  B: '2'\n  A: 1\n  C:\n",
			want:  Environment{"A=1", "B=2", "C"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wrapper struct {
				Env Environment `yaml:"environment"`
			}
			if err := yaml.Unmarshal([]byte(tc.input), &wrapper); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !reflect.DeepEqual(wrapper.Env, tc.want) {
				t.Fatalf("got %v, want %v", wrapper.Env, tc.want)
			}
		})
	}
}

func TestStringOrStringListForms(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  StringOrStringList
	}{
		{name: "string", input: "command: echo hi", want: StringOrStringList{"echo hi"}},
		{name: "list", input: "command: [echo, hi]", want: StringOrStringList{"echo", "hi"}},
		{name: "mapping keys sorted", input: "command:\n  b: 1\n  a: 2\n", want: StringOrStringList{"a", "b"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wrapper struct {
				Command StringOrStringList `yaml:"command"`
			}
			if err := yaml.Unmarshal([]byte(tc.input), &wrapper); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !reflect.DeepEqual(wrapper.Command, tc.want) {
				t.Fatalf("got %v, want %v", wrapper.Command, tc.want)
			}
		})
	}
}

func TestDependsOnForms(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  DependsOn
	}{
		{name: "short", input: "depends_on: [db, redis]", want: deps("db", "redis")},
		{
			name:  "long form conditions",
			input: "depends_on:\n  redis:\n    condition: service_started\n  db:\n    condition: service_healthy\n",
			want:  DependsOn{{Service: "db", Condition: conditionHealthy}, {Service: "redis", Condition: conditionStarted}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var wrapper struct {
				Deps DependsOn `yaml:"depends_on"`
			}
			if err := yaml.Unmarshal([]byte(tc.input), &wrapper); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if !reflect.DeepEqual(wrapper.Deps, tc.want) {
				t.Fatalf("got %v, want %v", wrapper.Deps, tc.want)
			}
		})
	}
}

func TestDeepMerge(t *testing.T) {
	base := map[string]interface{}{
		"services": map[string]interface{}{
			"web": map[string]interface{}{
				"image":       "nginx",
				"environment": []interface{}{"A=1"},
			},
		},
	}
	override := map[string]interface{}{
		"services": map[string]interface{}{
			"web": map[string]interface{}{
				"environment": []interface{}{"B=2"},
			},
		},
	}
	got := deepMerge(base, override).(map[string]interface{})
	web := got["services"].(map[string]interface{})["web"].(map[string]interface{})
	if web["image"] != "nginx" {
		t.Fatalf("image not preserved: %v", web["image"])
	}
	// Slices are replaced, not concatenated.
	if !reflect.DeepEqual(web["environment"], []interface{}{"B=2"}) {
		t.Fatalf("environment not replaced: %v", web["environment"])
	}
}

func TestOverridePath(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(base, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := overridePath(base); got != "" {
		t.Fatalf("expected no override, got %q", got)
	}

	override := filepath.Join(dir, "docker-compose.override.yml")
	if err := os.WriteFile(override, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := overridePath(base); got != override {
		t.Fatalf("got %q, want %q", got, override)
	}

	// compose.yaml should find compose.override.yaml.
	altBase := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(altBase, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	altOverride := filepath.Join(dir, "compose.override.yaml")
	if err := os.WriteFile(altOverride, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := overridePath(altBase); got != altOverride {
		t.Fatalf("got %q, want %q", got, altOverride)
	}
}

func TestSortedServicesDependencies(t *testing.T) {
	config := &Config{Services: map[string]*Service{
		"a": {Key: "a"},
		"b": {Key: "b", DependsOn: deps("a")},
		"c": {Key: "c", DependsOn: deps("b")},
	}}
	got := []string{}
	for _, svc := range sortedServices(config) {
		got = append(got, svc.Key)
	}
	want := []string{"a", "b", "c"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestSortedServicesCircularDoesNotHang(t *testing.T) {
	config := &Config{Services: map[string]*Service{
		"a": {Key: "a", DependsOn: deps("b")},
		"b": {Key: "b", DependsOn: deps("a")},
	}}
	got := sortedServices(config)
	if len(got) != 2 {
		t.Fatalf("got %d services, want 2", len(got))
	}
}

func TestServicesByProfile(t *testing.T) {
	config := &Config{Services: map[string]*Service{
		"always":  {Key: "always"},
		"dev":     {Key: "dev", Profiles: []string{"dev"}},
		"monitor": {Key: "monitor", Profiles: []string{"monitoring"}},
	}}
	got := map[string]bool{}
	for _, svc := range servicesByProfile(config, []string{"dev"}) {
		got[svc.Key] = true
	}
	if !got["always"] || !got["dev"] || got["monitor"] {
		t.Fatalf("unexpected profile filtering: %v", got)
	}
}

func TestGetConfigNamesAndMerge(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	dir := t.TempDir()
	base := filepath.Join(dir, "docker-compose.yml")
	baseYAML := `name: myproj
services:
  web:
    image: nginx:1
    environment: [A=1]
`
	if err := os.WriteFile(base, []byte(baseYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	override := filepath.Join(dir, "docker-compose.override.yml")
	overrideYAML := `services:
  web:
    environment: [B=2]
`
	if err := os.WriteFile(override, []byte(overrideYAML), 0o644); err != nil {
		t.Fatal(err)
	}

	config, err := getConfig(base, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	if config.Name != "myproj" {
		t.Fatalf("project name = %q, want myproj", config.Name)
	}
	if config.ProjectDir != dir {
		t.Fatalf("project dir = %q, want %q", config.ProjectDir, dir)
	}
	web := config.Services["web"]
	if web.Key != "web" || web.Name != "myproj-web" {
		t.Fatalf("service key/name = %q/%q", web.Key, web.Name)
	}
	if !reflect.DeepEqual(web.Environment, Environment{"B=2"}) {
		t.Fatalf("override not applied: %v", web.Environment)
	}

	// An explicit project name wins over the file's `name`.
	config, err = getConfig(base, "explicit")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	if config.Name != "explicit" || config.Services["web"].Name != "explicit-web" {
		t.Fatalf("explicit project name not applied: %q / %q", config.Name, config.Services["web"].Name)
	}
}

func TestInterpolate(t *testing.T) {
	env := map[string]string{"FOO": "bar", "EMPTY": ""}
	cases := []struct {
		input string
		want  string
	}{
		{"plain", "plain"},
		{"$FOO", "bar"},
		{"${FOO}", "bar"},
		{"${MISSING:-default}", "default"},
		{"${FOO:-default}", "bar"},
		{"${EMPTY:-default}", "default"},
		{"${EMPTY-default}", ""},
		{"${MISSING-default}", "default"},
		{"${FOO:+alt}", "alt"},
		{"${EMPTY:+alt}", ""},
		{"${MISSING:+alt}", ""},
		{"${EMPTY+alt}", "alt"},
		{"$$FOO", "$FOO"},
		{"a$$b", "a$b"},
		{"${FOO}-${FOO}", "bar-bar"},
		{"$FOO_suffix", ""}, // _ is part of the name, so FOO_suffix is unset
	}
	for _, tc := range cases {
		got, err := interpolate(tc.input, env)
		if err != nil {
			t.Errorf("interpolate(%q): %v", tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("interpolate(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}

	if _, err := interpolate("${MISSING:?need it}", env); err == nil {
		t.Fatal("expected an error for a required missing variable")
	}
}

func TestParseEnvFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".env")
	content := `# comment

A=1
export B=two words
C="quoted # not comment"
D='single'
E=value # trailing
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	values, err := parseEnvFile(path)
	if err != nil {
		t.Fatalf("parseEnvFile: %v", err)
	}
	want := map[string]string{
		"A": "1",
		"B": "two words",
		"C": "quoted # not comment",
		"D": "single",
		"E": "value",
	}
	if !reflect.DeepEqual(values, want) {
		t.Fatalf("got %v, want %v", values, want)
	}
}

func TestGetConfigInterpolationDotenvAndContainerName(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".env"), []byte("TAG=1.2\nPASSWORD=secret\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "docker-compose.yml")
	body := `services:
  web:
    container_name: custom-web
    image: nginx:${TAG}
    environment:
      - PASSWORD=${PASSWORD}
`
	if err := os.WriteFile(base, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := getConfig(base, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	web := config.Services["web"]
	if web.Image != "nginx:1.2" {
		t.Fatalf("image not interpolated: %q", web.Image)
	}
	if !reflect.DeepEqual(web.Environment, Environment{"PASSWORD=secret"}) {
		t.Fatalf("environment not interpolated: %v", web.Environment)
	}
	if web.Name != "custom-web" {
		t.Fatalf("container_name not honored: %q", web.Name)
	}
}

func TestGetConfigProjectFromEnv(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "Env Proj")
	dir := t.TempDir()
	base := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(base, []byte("services:\n  web:\n    image: nginx\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	config, err := getConfig(base, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	if config.Name != "env-proj" {
		t.Fatalf("project name = %q, want env-proj", config.Name)
	}
}

func TestSanitizeProjectName(t *testing.T) {
	cases := map[string]string{
		"My Project":   "my-project",
		"Already_ok-1": "already_ok-1",
		"---":          "default",
		"":             "default",
		"UPPER":        "upper",
		"a/b":          "a-b",
	}
	for input, want := range cases {
		if got := sanitizeProjectName(input); got != want {
			t.Errorf("sanitizeProjectName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestPrintableYAML(t *testing.T) {
	config := &Config{Name: "proj", Services: map[string]*Service{
		"web": {
			Key:         "web",
			Name:        "custom-web",
			Image:       "nginx:1",
			Environment: Environment{"A=1"},
		},
	}}
	out, err := config.PrintableYAML()
	if err != nil {
		t.Fatalf("PrintableYAML: %v", err)
	}
	text := string(out)
	for _, want := range []string{"name: proj", "container_name: custom-web", "image: nginx:1", "A=1"} {
		if !strings.Contains(text, want) {
			t.Errorf("output missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "deploy:") || strings.Contains(text, "restart:") {
		t.Errorf("output contains empty fields:\n%s", text)
	}
}

func TestGetConfigResolvesNetworksAndVolumes(t *testing.T) {
	t.Setenv("COMPOSE_PROJECT_NAME", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "docker-compose.yml")
	body := `services:
  web:
    image: nginx:1
    networks: [backend, externalnet]
    volumes:
      - dbdata:/data
      - ./local:/local
networks:
  backend:
    name: custom-net
  externalnet:
    external: true
volumes:
  dbdata: {}
`
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	config, err := getConfig(path, "proj")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	web := config.Services["web"]
	wantNetworks := StringOrStringList{"custom-net", "externalnet"}
	if !reflect.DeepEqual(web.Networks, wantNetworks) {
		t.Fatalf("networks = %v, want %v", web.Networks, wantNetworks)
	}
	wantVolumes := VolumeList{
		{Type: "volume", Source: "proj_dbdata", Target: "/data"},
		{Type: "bind", Source: "./local", Target: "/local"},
	}
	if !reflect.DeepEqual(web.Volumes, wantVolumes) {
		t.Fatalf("volumes = %v, want %v", web.Volumes, wantVolumes)
	}

	if got := config.NetworkName("backend"); got != "custom-net" {
		t.Errorf("NetworkName(backend) = %q, want custom-net", got)
	}
	if got := config.NetworkName("externalnet"); got != "externalnet" {
		t.Errorf("NetworkName(externalnet) = %q, want externalnet", got)
	}
	if got := config.NetworkName("undeclared"); got != "undeclared" {
		t.Errorf("NetworkName(undeclared) = %q, want undeclared", got)
	}
	if got := config.VolumeName("dbdata"); got != "proj_dbdata" {
		t.Errorf("VolumeName(dbdata) = %q, want proj_dbdata", got)
	}
	if got := config.VolumeName("undeclared"); got != "undeclared" {
		t.Errorf("VolumeName(undeclared) = %q, want undeclared", got)
	}
}

func TestShellCommandSplitsStrings(t *testing.T) {
	path := writeCompose(t, `services:
  lint:
    image: yamllint:1
    command: '-f colored .'
  sh:
    image: alpine:3
    entrypoint: /bin/sh -c
    command: "echo 'two words' \"double \\\"quoted\\\"\" back\\ slash"
  exec:
    image: alpine:3
    command: ["echo", "a b"]
`)
	config, err := getConfig(path, "")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	cases := []struct {
		got, want []string
	}{
		{config.Services["lint"].Command, []string{"-f", "colored", "."}},
		{config.Services["sh"].Entrypoint, []string{"/bin/sh", "-c"}},
		{config.Services["sh"].Command, []string{"echo", "two words", `double "quoted"`, "back slash"}},
		{config.Services["exec"].Command, []string{"echo", "a b"}},
	}
	for _, tc := range cases {
		if !reflect.DeepEqual(tc.got, tc.want) {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestShellCommandRejectsUnterminatedQuotes(t *testing.T) {
	for _, command := range []string{`"echo 'hi"`, `'echo "hi'`} {
		path := writeCompose(t, "services:\n  web:\n    image: nginx:1\n    command: "+command+"\n")
		if _, err := getConfig(path, ""); err == nil || !strings.Contains(err.Error(), "unterminated") {
			t.Errorf("command %s: err = %v, want unterminated quote error", command, err)
		}
	}
}
