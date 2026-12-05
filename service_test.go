package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestSplitImageReference(t *testing.T) {
	cases := []struct {
		ref      string
		wantRepo string
		wantVer  string
		wantDig  bool
	}{
		{"redis:7-alpine", "redis", "7-alpine", false},
		{"redis", "redis", "latest", false},
		{"docker.io/library/redis:7", "docker.io/library/redis", "7", false},
		{"localhost:5000/app", "localhost:5000/app", "latest", false},
		{"localhost:5000/app:1", "localhost:5000/app", "1", false},
		{"img@sha256:abc", "img", "sha256:abc", true},
	}
	for _, tc := range cases {
		repo, ver, dig := splitImageReference(tc.ref)
		if repo != tc.wantRepo || ver != tc.wantVer || dig != tc.wantDig {
			t.Errorf("splitImageReference(%q) = (%q, %q, %v), want (%q, %q, %v)",
				tc.ref, repo, ver, dig, tc.wantRepo, tc.wantVer, tc.wantDig)
		}
	}
}

func TestImageDiffers(t *testing.T) {
	cases := []struct {
		configured string
		actual     string
		want       bool
	}{
		{"redis:7", "redis:7", false},
		{"redis:7", "docker.io/library/redis:7", false},
		{"redis", "docker.io/library/redis:latest", false},
		{"redis:7", "redis:8", true},
		{"mysql:8", "postgres:8", true},
		{"localhost:5000/app:1", "localhost:5000/app:2", true},
		{"img@sha256:abc", "img@sha256:abc", false},
		{"img@sha256:abc", "img@sha256:def", true},
	}
	for _, tc := range cases {
		if got := imageDiffers(tc.configured, tc.actual); got != tc.want {
			t.Errorf("imageDiffers(%q, %q) = %v, want %v", tc.configured, tc.actual, got, tc.want)
		}
	}
}

func TestTranslateVolume(t *testing.T) {
	base := t.TempDir()
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		spec string
		want string
	}{
		{
			name: "relative bind",
			spec: "./data:/data",
			want: "type=bind,source=" + filepath.Join(base, "data") + ",target=/data",
		},
		{
			name: "absolute bind readonly",
			spec: "/tmp/host:/data:ro",
			want: "type=bind,source=/tmp/host,target=/data,readonly",
		},
		{
			name: "named volume",
			spec: "dbdata:/var/lib/mysql",
			want: "type=volume,source=dbdata,target=/var/lib/mysql",
		},
		{
			name: "named volume readonly",
			spec: "dbdata:/var/lib/mysql:ro",
			want: "type=volume,source=dbdata,target=/var/lib/mysql,readonly",
		},
		{
			name: "anonymous volume",
			spec: "/data",
			want: "type=volume,target=/data",
		},
		{
			name: "home relative bind",
			spec: "~/share:/share",
			want: "type=bind,source=" + filepath.Join(home, "share") + ",target=/share",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := translateVolume(tc.spec, base)
			if err != nil {
				t.Fatalf("translateVolume: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if _, err := translateVolume("src:", base); err == nil {
		t.Fatal("expected error for volume without a target")
	}
}

func TestRunArgs(t *testing.T) {
	base := t.TempDir()
	service := &Service{
		Name:       "proj-web",
		ProjectDir: base,
		Image:      "nginx:1",
		Platform:   "linux/amd64",
		Workdir:    "/app",
		Ports:      []string{"8080:80"},
		Environment: Environment{
			"A=1",
		},
		Entrypoint: StringOrStringList{"/bin/sh", "-c"},
		Command:    StringOrStringList{"echo", "hi"},
		Volumes:    []string{"./data:/data", "dbdata:/var/lib"},
	}
	service.Deploy.Resources.Limits.Memory = "2G"

	args, err := service.RunArgs(true, []string{"extra"})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}

	wantSubsequences := [][]string{
		{"run", "--name", "proj-web"},
		{"--detach"},
		{"--platform", "linux/amd64"},
		{"--workdir", "/app"},
		{"--memory", "2G"},
		{"-p", "8080:80"},
		{"--env", "A=1"},
		{"--mount", "type=bind,source=" + filepath.Join(base, "data") + ",target=/data"},
		{"--mount", "type=volume,source=dbdata,target=/var/lib"},
		{"--entrypoint", "/bin/sh"},
		{"nginx:1", "-c", "echo", "hi", "extra"},
	}
	for _, want := range wantSubsequences {
		if !hasSubsequence(args, want) {
			t.Errorf("args %v missing subsequence %v", args, want)
		}
	}
}

func TestRunArgsDetachFlag(t *testing.T) {
	service := &Service{Name: "proj-web", Image: "nginx:1"}
	args, err := service.RunArgs(false, nil)
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	if hasSubsequence(args, []string{"--detach"}) {
		t.Fatalf("did not expect --detach in %v", args)
	}
	got := args[len(args)-1]
	if got != "nginx:1" {
		t.Fatalf("expected image last, got %q in %v", got, args)
	}
	if !reflect.DeepEqual(args[:1], []string{"run"}) {
		t.Fatalf("unexpected args: %v", args)
	}
}
