package main

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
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
		Entrypoint: ShellCommand{"/bin/sh", "-c"},
		Command:    ShellCommand{"echo", "hi"},
		Volumes:    shortVolumes("./data:/data", "dbdata:/var/lib"),
	}
	service.Deploy.Resources.Limits.Memory = "2G"

	args, err := service.RunArgs(RunOptions{Detach: true, Extra: []string{"extra"}})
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
	args, err := service.RunArgs(RunOptions{Detach: false})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	if hasSubsequence(args, []string{"--detach"}) {
		t.Fatalf("did not expect --detach in %v", args)
	}
	if !hasSubsequence(args, []string{"nginx:1"}) {
		t.Fatalf("expected image in %v", args)
	}
	if !reflect.DeepEqual(args[:1], []string{"run"}) {
		t.Fatalf("unexpected args: %v", args)
	}
}

func TestEnvVarsEnvFileAndOverride(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "extra.env"), []byte("A=fromfile\nB=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := &Service{
		ProjectDir:  dir,
		EnvFile:     StringOrStringList{"extra.env"},
		Environment: Environment{"A=inline", "C=3", "HOSTONLY"},
	}
	got, err := service.EnvVars()
	if err != nil {
		t.Fatalf("EnvVars: %v", err)
	}
	want := []string{"A=inline", "B=2", "C=3", "HOSTONLY"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestEnvVarsMissingEnvFile(t *testing.T) {
	service := &Service{
		ProjectDir: t.TempDir(),
		EnvFile:    StringOrStringList{"missing.env"},
	}
	if _, err := service.EnvVars(); err == nil {
		t.Fatal("expected an error for a missing env_file")
	}
}

func TestRunArgsExtraFields(t *testing.T) {
	service := &Service{
		Name:     "proj-web",
		Image:    "nginx:1",
		User:     "1000",
		Init:     true,
		ReadOnly: true,
		ShmSize:  "64M",
		Labels:   Environment{"tier=web"},
		CapAdd:   StringOrStringList{"NET_ADMIN"},
		CapDrop:  StringOrStringList{"MKNOD"},
		Tmpfs:    StringOrStringList{"/tmp"},
		DNS:      StringOrStringList{"1.1.1.1"},
		Networks: StringOrStringList{"backend"},
	}
	service.Deploy.Resources.Limits.Cpus = "0.5"

	args, err := service.RunArgs(RunOptions{Detach: true})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	for _, want := range [][]string{
		{"--user", "1000"},
		{"--init"},
		{"--read-only"},
		{"--shm-size", "64M"},
		{"--label", "tier=web"},
		{"--cap-add", "NET_ADMIN"},
		{"--cap-drop", "MKNOD"},
		{"--tmpfs", "/tmp"},
		{"--dns", "1.1.1.1"},
		{"--network", "backend"},
		{"--cpus", "0.5"},
	} {
		if !hasSubsequence(args, want) {
			t.Errorf("args %v missing subsequence %v", args, want)
		}
	}
}

func TestStopGracePeriod(t *testing.T) {
	cases := []struct {
		period string
		want   []string
	}{
		{"10s", []string{"stop", "--time", "10", "proj-db"}},
		{"1m", []string{"stop", "--time", "60", "proj-db"}},
		{"7", []string{"stop", "--time", "7", "proj-db"}},
		{"nonsense", []string{"stop", "proj-db"}},
		{"", []string{"stop", "proj-db"}},
	}
	for _, tc := range cases {
		r := &fakeRunner{}
		service := &Service{Name: "proj-db", StopGracePeriod: tc.period}
		if err := service.Stop(r); err != nil {
			t.Fatalf("Stop: %v", err)
		}
		if len(r.runCalls) != 1 || !reflect.DeepEqual(r.runCalls[0], tc.want) {
			t.Errorf("period %q: got %v, want %v", tc.period, r.runCalls, tc.want)
		}
	}
}

func TestEnsureImage(t *testing.T) {
	service := &Service{Key: "web", Image: "nginx:1"}

	// Default (missing) pulls when the image is absent.
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return nil, errors.New("missing")
	}}
	if err := service.EnsureImage(r); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}
	if want := [][]string{{"image", "pull", "nginx:1"}}; !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}

	// Available image is not pulled.
	r = &fakeRunner{outputFn: func(args []string) ([]byte, error) { return []byte("[]"), nil }}
	if err := service.EnsureImage(r); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}
	if len(r.runCalls) != 0 {
		t.Fatalf("expected no pull, got %v", r.runCalls)
	}

	// always pulls even when present.
	service.PullPolicy = "always"
	r = &fakeRunner{outputFn: func(args []string) ([]byte, error) { return []byte("[]"), nil }}
	if err := service.EnsureImage(r); err != nil {
		t.Fatalf("EnsureImage: %v", err)
	}
	if len(r.runCalls) != 1 {
		t.Fatalf("expected a pull, got %v", r.runCalls)
	}

	// never fails when the image is absent.
	service.PullPolicy = "never"
	r = &fakeRunner{outputFn: func(args []string) ([]byte, error) { return nil, errors.New("missing") }}
	if err := service.EnsureImage(r); err == nil {
		t.Fatal("expected an error when pull_policy is never and the image is missing")
	}
}

func TestExec(t *testing.T) {
	service := &Service{Name: "proj-db"}
	r := &fakeRunner{}
	if err := service.Exec(r, []string{"sh", "-c", "echo hi"}); err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if !hasSubsequence(r.runCalls[0], []string{"proj-db", "sh", "-c", "echo hi"}) {
		t.Fatalf("unexpected exec args: %v", r.runCalls[0])
	}
}

func TestRestartService(t *testing.T) {
	service := &Service{Key: "web", Name: "proj-web", Image: "nginx:1"}

	// Missing container is created.
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if args[0] == "inspect" {
			return nil, ErrContainerNotFound
		}
		return []byte("[]"), nil
	}}
	if err := service.RestartService(r); err != nil {
		t.Fatalf("RestartService: %v", err)
	}
	if len(r.runStderrCalls) != 1 || r.runStderrCalls[0][0] != "run" {
		t.Fatalf("expected a run call, got %v", r.runStderrCalls)
	}

	// Running container is stopped then started.
	r = &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return []byte(`[{"status":{"state":"running"}}]`), nil
	}}
	if err := service.RestartService(r); err != nil {
		t.Fatalf("RestartService: %v", err)
	}
	want := [][]string{{"stop", "proj-web"}, {"start", "proj-web"}}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}
}

func TestRemove(t *testing.T) {
	r := &fakeRunner{}
	service := &Service{Name: "proj-web"}
	if err := service.Remove(r); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if want := [][]string{{"delete", "proj-web"}}; !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}
}

func trackingLabel(args []string, key string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--label" && strings.HasPrefix(args[i+1], key+"=") {
			return strings.TrimPrefix(args[i+1], key+"=")
		}
	}
	return ""
}

func TestRunArgsTrackingLabelsAndHash(t *testing.T) {
	service := &Service{Key: "web", Name: "proj-web", Project: "proj", Image: "nginx:1"}
	args, err := service.RunArgs(RunOptions{Detach: true})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	if got := trackingLabel(args, labelProject); got != "proj" {
		t.Fatalf("project label = %q, want proj", got)
	}
	if got := trackingLabel(args, labelService); got != "web" {
		t.Fatalf("service label = %q, want web", got)
	}
	hash := trackingLabel(args, labelConfigHash)
	if hash == "" {
		t.Fatal("missing config-hash label")
	}
	desired, err := service.DesiredConfigHash()
	if err != nil {
		t.Fatalf("DesiredConfigHash: %v", err)
	}
	if hash != desired {
		t.Fatalf("label hash %q != desired %q", hash, desired)
	}

	service.Image = "nginx:2"
	changedHash, err := service.DesiredConfigHash()
	if err != nil {
		t.Fatalf("DesiredConfigHash: %v", err)
	}
	if changedHash == desired {
		t.Fatal("config hash did not change when the image changed")
	}
}

func TestNeedsRecreate(t *testing.T) {
	service := &Service{Key: "web", Name: "proj-web", Project: "proj", Image: "nginx:1"}
	desired, err := service.DesiredConfigHash()
	if err != nil {
		t.Fatalf("DesiredConfigHash: %v", err)
	}

	data := &InspectData{}
	data.Configuration.Image.Reference = "nginx:1"
	data.Configuration.Labels = map[string]string{labelConfigHash: desired}
	if changed, _, err := service.NeedsRecreate(data); err != nil || changed {
		t.Fatalf("expected no recreate for matching hash (changed=%v err=%v)", changed, err)
	}

	data.Configuration.Labels[labelConfigHash] = "stale"
	if changed, reason, _ := service.NeedsRecreate(data); !changed || reason != "configuration changed" {
		t.Fatalf("expected configuration change (changed=%v reason=%q)", changed, reason)
	}

	// Containers created before tracking was added are compared by image.
	data.Configuration.Labels = nil
	if changed, _, _ := service.NeedsRecreate(data); changed {
		t.Fatal("expected no recreate for an untracked container with the same image")
	}
	data.Configuration.Image.Reference = "nginx:2"
	if changed, reason, _ := service.NeedsRecreate(data); !changed || reason != "image changed" {
		t.Fatalf("expected image change (changed=%v reason=%q)", changed, reason)
	}
}

// TestRunArgsPutsLabelsBeforeImage guards against tracking labels being passed
// to the container's process: the runtime forwards everything after the image.
func TestRunArgsPutsLabelsBeforeImage(t *testing.T) {
	service := &Service{Key: "web", Name: "proj-web", Project: "proj", Image: "nginx:1", Command: ShellCommand{"echo", "hi"}}

	args, err := service.RunArgs(RunOptions{Detach: true})
	if err != nil {
		t.Fatalf("RunArgs: %v", err)
	}
	if got := args[len(args)-3:]; !reflect.DeepEqual(got, []string{"nginx:1", "echo", "hi"}) {
		t.Fatalf("args end with %q, want image then command: %v", got, args)
	}
	if trackingLabel(args[:len(args)-3], labelConfigHash) == "" {
		t.Fatalf("tracking labels missing before the image: %v", args)
	}
}

// TestMountArgsSkipsFileCoveredByDirectoryMount covers a git worktree, where
// `.git` is a file the runtime cannot bind-mount but `./:/app` already exposes.
func TestMountArgsSkipsFileCoveredByDirectoryMount(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, ".git"), []byte("gitdir: /elsewhere\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	service := &Service{ProjectDir: base, Volumes: shortVolumes("./:/app", ".git/:/app/.git")}

	args, err := service.mountArgs()
	if err != nil {
		t.Fatalf("mountArgs: %v", err)
	}
	want := []string{"--mount", "type=bind,source=" + base + ",target=/app"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("mountArgs = %v, want %v", args, want)
	}
}

func TestMountArgsKeepsFileMountsNotCovered(t *testing.T) {
	base := t.TempDir()
	if err := os.WriteFile(filepath.Join(base, "config"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cases := [][]string{
		{"./config:/etc/config"},                  // no directory mount
		{"./:/app", "./config:/etc/config"},       // directory mounted elsewhere
		{"./:/app:ro", "./config:/app/config"},    // covering mount is read-only
		{"/tmp:/tmp", "./config:/app/config"},     // directory does not contain the file
		{"./:/app", "./missing:/app/missing"},     // source does not exist
		{"dbdata:/data", "./config:/data/config"}, // named volume, not a bind
	}
	for _, volumes := range cases {
		service := &Service{ProjectDir: base, Volumes: shortVolumes(volumes...)}
		args, err := service.mountArgs()
		if err != nil {
			t.Fatalf("mountArgs(%v): %v", volumes, err)
		}
		if len(args) != 2*len(volumes) {
			t.Errorf("mountArgs(%v) = %v, want every volume mounted", volumes, args)
		}
	}
}
