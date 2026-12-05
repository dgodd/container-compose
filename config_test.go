package main

import (
	"os"
	"path/filepath"
	"reflect"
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
		{name: "short", input: "depends_on: [db, redis]", want: DependsOn{"db", "redis"}},
		{
			name:  "long form conditions",
			input: "depends_on:\n  redis:\n    condition: service_started\n  db:\n    condition: service_healthy\n",
			want:  DependsOn{"db", "redis"},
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
		"b": {Key: "b", DependsOn: DependsOn{"a"}},
		"c": {Key: "c", DependsOn: DependsOn{"b"}},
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
		"a": {Key: "a", DependsOn: DependsOn{"b"}},
		"b": {Key: "b", DependsOn: DependsOn{"a"}},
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
