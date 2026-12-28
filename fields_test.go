package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestPortListForms(t *testing.T) {
	input := `ports:
  - "8080:80"
  - 9000
  - target: 80
    published: 8081
  - target: 53
    published: "5353"
    host_ip: 127.0.0.1
    protocol: udp
  - target: 443
    protocol: tcp
`
	var wrapper struct {
		Ports PortList `yaml:"ports"`
	}
	if err := yaml.Unmarshal([]byte(input), &wrapper); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := PortList{"8080:80", "9000", "8081:80", "127.0.0.1:5353:53/udp", "443"}
	if !reflect.DeepEqual(wrapper.Ports, want) {
		t.Fatalf("got %v, want %v", wrapper.Ports, want)
	}

	if err := yaml.Unmarshal([]byte("ports:\n  - published: 80\n"), &wrapper); err == nil {
		t.Fatal("expected an error for a long-form port without target")
	}
}

func TestVolumeListForms(t *testing.T) {
	input := `volumes:
  - ./src:/app:ro
  - dbdata:/var/lib/db
  - /anon
  - type: bind
    source: relative/dir
    target: /data
    read_only: true
  - type: volume
    source: cache
    target: /cache
  - type: tmpfs
    target: /tmp
  - source: ./inferred
    target: /inferred
`
	var wrapper struct {
		Volumes VolumeList `yaml:"volumes"`
	}
	if err := yaml.Unmarshal([]byte(input), &wrapper); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	want := VolumeList{
		{Type: "bind", Source: "./src", Target: "/app", ReadOnly: true},
		{Type: "volume", Source: "dbdata", Target: "/var/lib/db"},
		{Type: "volume", Target: "/anon"},
		{Type: "bind", Source: "relative/dir", Target: "/data", ReadOnly: true},
		{Type: "volume", Source: "cache", Target: "/cache"},
		{Type: "tmpfs", Target: "/tmp"},
		{Type: "bind", Source: "./inferred", Target: "/inferred"},
	}
	if !reflect.DeepEqual(wrapper.Volumes, want) {
		t.Fatalf("got %+v\nwant %+v", wrapper.Volumes, want)
	}

	for _, bad := range []string{
		"volumes:\n  - src:\n",
		"volumes:\n  - type: bind\n    target: /x\n",
		"volumes:\n  - type: tmpfs\n    source: x\n    target: /x\n",
		"volumes:\n  - type: npipe\n    source: x\n    target: /x\n",
		"volumes:\n  - source: x\n",
	} {
		if err := yaml.Unmarshal([]byte(bad), &wrapper); err == nil {
			t.Errorf("expected an error for %q", bad)
		}
	}
}

func TestLongVolumeMountArgs(t *testing.T) {
	base := t.TempDir()
	service := &Service{
		Name:       "p-web",
		Image:      "nginx:1",
		ProjectDir: base,
		Volumes: VolumeList{
			{Type: "bind", Source: "relative/dir", Target: "/data", ReadOnly: true},
			{Type: "tmpfs", Target: "/tmp"},
		},
	}
	args, err := service.RunArgs(RunOptions{Detach: true})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	for _, want := range [][]string{
		{"--mount", "type=bind,source=" + filepath.Join(base, "relative/dir") + ",target=/data,readonly"},
		{"--tmpfs", "/tmp"},
	} {
		if !hasSubsequence(args, want) {
			t.Errorf("args %v missing %v", args, want)
		}
	}
}

func TestServiceVolumeMarshal(t *testing.T) {
	cases := []struct {
		volume ServiceVolume
		want   string
	}{
		{ServiceVolume{Type: "bind", Source: "./src", Target: "/app", ReadOnly: true}, "./src:/app:ro\n"},
		{ServiceVolume{Type: "volume", Source: "data", Target: "/data"}, "data:/data\n"},
		{ServiceVolume{Type: "volume", Target: "/anon"}, "/anon\n"},
		{ServiceVolume{Type: "tmpfs", Target: "/tmp"}, "target: /tmp\ntype: tmpfs\n"},
		{ServiceVolume{Type: "bind", Source: "rel", Target: "/x"}, "source: rel\ntarget: /x\ntype: bind\n"},
	}
	for _, tc := range cases {
		out, err := yaml.Marshal(tc.volume)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if string(out) != tc.want {
			t.Errorf("marshal %+v = %q, want %q", tc.volume, out, tc.want)
		}
	}
}

func TestDependsOnRejectsUnknownCondition(t *testing.T) {
	var wrapper struct {
		Deps DependsOn `yaml:"depends_on"`
	}
	input := "depends_on:\n  db:\n    condition: service_ready\n"
	if err := yaml.Unmarshal([]byte(input), &wrapper); err == nil {
		t.Fatal("expected an error for an unknown condition")
	}
	if err := yaml.Unmarshal([]byte("depends_on:\n  db:\n"), &wrapper); err != nil {
		t.Fatalf("null long-form entry: %v", err)
	}
	if want := deps("db"); !reflect.DeepEqual(wrapper.Deps, want) {
		t.Fatalf("got %v, want %v", wrapper.Deps, want)
	}
}

func TestPrintableYAMLDependsOnAndVolumes(t *testing.T) {
	path := writeCompose(t, `services:
  db:
    image: postgres:16
    healthcheck:
      test: pg_isready
  web:
    image: nginx:1
    depends_on:
      db:
        condition: service_healthy
    volumes:
      - type: tmpfs
        target: /tmp
`)
	config, err := getConfig(path, "p")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	out, err := config.PrintableYAML()
	if err != nil {
		t.Fatalf("PrintableYAML: %v", err)
	}
	text := string(out)
	for _, want := range []string{"condition: service_healthy", "type: tmpfs", "- CMD-SHELL"} {
		if !strings.Contains(text, want) {
			t.Errorf("config output missing %q:\n%s", want, text)
		}
	}
}

func TestHealthTestForms(t *testing.T) {
	cases := []struct {
		input string
		want  []string
		ok    bool
	}{
		{`test: curl -f http://localhost`, []string{"/bin/sh", "-c", "curl -f http://localhost"}, true},
		{`test: ["CMD", "pg_isready", "-U", "app"]`, []string{"pg_isready", "-U", "app"}, true},
		{`test: ["CMD-SHELL", "exit 0"]`, []string{"/bin/sh", "-c", "exit 0"}, true},
		{`test: ["NONE"]`, nil, false},
		{"test: [CMD, x]\ndisable: true", nil, false},
	}
	for _, tc := range cases {
		var h Healthcheck
		if err := yaml.Unmarshal([]byte(tc.input), &h); err != nil {
			t.Fatalf("unmarshal %q: %v", tc.input, err)
		}
		got, ok := h.probeArgs()
		if ok != tc.ok || !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%q: probeArgs = %v, %v; want %v, %v", tc.input, got, ok, tc.want, tc.ok)
		}
	}
	var nilCheck *Healthcheck
	if _, ok := nilCheck.probeArgs(); ok {
		t.Error("nil healthcheck should not probe")
	}
}

func TestVolumeSubOptions(t *testing.T) {
	input := `volumes:
  - type: bind
    source: ./must-exist
    target: /a
    bind:
      create_host_path: false
      propagation: rshared
  - type: volume
    source: data
    target: /b
    volume:
      nocopy: true
      subpath: sub
  - type: tmpfs
    target: /c
    tmpfs:
      size: 1000000
      mode: 1777
`
	var wrapper struct {
		Volumes VolumeList `yaml:"volumes"`
	}
	if err := yaml.Unmarshal([]byte(input), &wrapper); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	v := wrapper.Volumes
	if !v[0].NoCreateHostPath || !reflect.DeepEqual(v[0].Ignored, []string{"bind.propagation"}) {
		t.Errorf("bind = %+v", v[0])
	}
	if !reflect.DeepEqual(v[1].Ignored, []string{"volume.nocopy", "volume.subpath"}) {
		t.Errorf("volume = %+v", v[1])
	}
	if !reflect.DeepEqual(v[2].Ignored, []string{"tmpfs.size", "tmpfs.mode"}) {
		t.Errorf("tmpfs = %+v", v[2])
	}

	out, err := yaml.Marshal(v[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "create_host_path: false") {
		t.Errorf("marshal should keep create_host_path: false:\n%s", out)
	}
}

func TestIgnoredVolumeOptionsWarn(t *testing.T) {
	path := writeCompose(t, `services:
  web:
    image: nginx:1
    volumes:
      - type: tmpfs
        target: /tmp
        tmpfs:
          size: 64m
`)
	config, err := getConfig(path, "p")
	if err != nil {
		t.Fatalf("getConfig: %v", err)
	}
	warnings := strings.Join(config.Warnings(), "\n")
	if !strings.Contains(warnings, "volume /tmp: tmpfs.size") {
		t.Fatalf("expected a warning, got %q", warnings)
	}
}

func TestStartCreatesMissingBindSource(t *testing.T) {
	base := t.TempDir()
	service := &Service{Name: "p-web", Image: "nginx:1", ProjectDir: base, Volumes: shortVolumes("./data/nested:/data")}
	r := &fakeRunner{}
	if err := service.Start(r, RunOptions{Detach: true}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if info, err := os.Stat(filepath.Join(base, "data", "nested")); err != nil || !info.IsDir() {
		t.Fatalf("expected the bind source to be created: %v", err)
	}

	service.Volumes = VolumeList{{Type: "bind", Source: "./absent", Target: "/x", NoCreateHostPath: true}}
	r = &fakeRunner{}
	if err := service.Start(r, RunOptions{Detach: true}); err == nil || !strings.Contains(err.Error(), "create_host_path") {
		t.Fatalf("expected a missing-source error, got %v", err)
	}
	if len(r.runStderrCalls) != 0 {
		t.Fatalf("should not run the container, got %v", r.runStderrCalls)
	}
	if _, err := os.Stat(filepath.Join(base, "absent")); err == nil {
		t.Fatal("source should not be created when create_host_path is false")
	}
}
