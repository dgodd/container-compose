package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Network is a network attachment reported by `container inspect`.
type Network struct {
	Address  string `json:"ipv4Address"`
	Gateway  string `json:"ipv4Gateway"`
	Hostname string `json:"hostname"`
	Network  string `json:"network"`
}

// InspectConfigImage is the image section of `container inspect` output.
type InspectConfigImage struct {
	Reference string `json:"reference"`
}

// InspectConfiguration is the configuration section of `container inspect` output.
type InspectConfiguration struct {
	Image  InspectConfigImage `json:"image"`
	Labels map[string]string  `json:"labels"`
}

// InspectStatus is the nested status object returned by `container inspect`.
type InspectStatus struct {
	State    string    `json:"state"`
	Networks []Network `json:"networks"`
}

// InspectData is the subset of `container inspect` output used by this tool.
type InspectData struct {
	Status        InspectStatus        `json:"status"`
	Configuration InspectConfiguration `json:"configuration"`
}

// Inspect returns the container's current state, or ErrContainerNotFound when
// the container does not exist yet.
func (s *Service) Inspect(r Runner) (*InspectData, error) {
	out, err := r.Output("inspect", s.Name)
	if err != nil {
		return nil, err
	}
	var inspectData []InspectData
	if err := json.Unmarshal(out, &inspectData); err != nil {
		return nil, fmt.Errorf("parsing inspect output for %s: %w", s.Name, err)
	}
	if len(inspectData) == 0 {
		return nil, fmt.Errorf("no data found for service %s", s.Name)
	}
	return &inspectData[0], nil
}

// RunOptions controls how `container run` is invoked.
type RunOptions struct {
	// Detach runs the container in the background.
	Detach bool
	// Foreground runs the container attached to stdout/stderr without stdin,
	// so the call returns the container's exit status. It is used for
	// dependencies with `condition: service_completed_successfully`.
	Foreground bool
	// OneOff removes the container when it stops, for `run` invocations.
	OneOff bool
	// Extra is appended as positional arguments after the image.
	Extra []string
}

// Tracking labels applied to every container this tool creates. They support
// configuration-change detection and project/orphan discovery.
const (
	labelProject    = "com.dgodd.container-compose.project"
	labelService    = "com.dgodd.container-compose.service"
	labelConfigHash = "com.dgodd.container-compose.config-hash"
)

// RunArgs builds the full `container run` argument list, including tracking
// labels. The config hash is always that of the detached form (see
// DesiredConfigHash), so how a container was run (detached or in the
// foreground) does not by itself make it look changed. The labels go before
// the image: the runtime passes everything after the image to the container's
// process.
func (s *Service) RunArgs(opts RunOptions) ([]string, error) {
	options, positional, err := s.buildRunArgs(opts)
	if err != nil {
		return nil, err
	}
	hash, err := s.DesiredConfigHash()
	if err != nil {
		return nil, err
	}
	args := append(options,
		"--label", labelProject+"="+s.Project,
		"--label", labelService+"="+s.Key,
		"--label", labelConfigHash+"="+hash,
	)
	return append(args, positional...), nil
}

// DesiredConfigHash returns the hash of the arguments that would create the
// service's long-lived container.
func (s *Service) DesiredConfigHash() (string, error) {
	options, positional, err := s.buildRunArgs(RunOptions{Detach: true})
	if err != nil {
		return "", err
	}
	return configHash(append(options, positional...)), nil
}

func configHash(args []string) string {
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	return fmt.Sprintf("%x", sum)
}

// NeedsRecreate reports whether an existing container was created from a
// different configuration. Containers created before tracking was introduced
// are compared by image reference only.
func (s *Service) NeedsRecreate(data *InspectData) (bool, string, error) {
	desired, err := s.DesiredConfigHash()
	if err != nil {
		return false, "", err
	}
	if actual := data.Configuration.Labels[labelConfigHash]; actual != "" {
		if actual != desired {
			return true, "configuration changed", nil
		}
		return false, "", nil
	}
	if ref := data.Configuration.Image.Reference; ref != "" && imageDiffers(s.Image, ref) {
		return true, "image changed", nil
	}
	return false, "", nil
}

// buildRunArgs builds the runtime arguments without tracking labels, split
// into the `container run` options and the positional image and command.
func (s *Service) buildRunArgs(opts RunOptions) (options, positional []string, err error) {
	args := []string{"run", "--name", s.Name}
	if opts.OneOff {
		args = append(args, "--rm")
	}
	switch {
	case opts.Detach:
		args = append(args, "--detach")
	case opts.Foreground:
		// Attached output, no stdin: the call returns the exit status.
	default:
		// Attached runs should keep stdin open for interactive commands.
		args = append(args, "-i")
		if isTerminal(os.Stdin) {
			args = append(args, "-t")
		}
	}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	if domain := os.Getenv("CONTAINER_COMPOSE_DNS_DOMAIN"); domain != "" {
		args = append(args, "--dns-domain", domain)
	}
	if s.Workdir != "" {
		args = append(args, "--workdir", s.Workdir)
	}
	if s.Deploy.Resources.Limits.Memory != "" {
		args = append(args, "--memory", s.Deploy.Resources.Limits.Memory)
	}
	if cpus := s.Deploy.Resources.Limits.Cpus; cpus != "" {
		args = append(args, "--cpus", cpus)
	}
	if s.User != "" {
		args = append(args, "--user", s.User)
	}
	if s.Init {
		args = append(args, "--init")
	}
	if s.ReadOnly {
		args = append(args, "--read-only")
	}
	if s.ShmSize != "" {
		args = append(args, "--shm-size", s.ShmSize)
	}
	for _, capability := range s.CapAdd {
		args = append(args, "--cap-add", capability)
	}
	for _, capability := range s.CapDrop {
		args = append(args, "--cap-drop", capability)
	}
	for _, tmpfs := range s.Tmpfs {
		args = append(args, "--tmpfs", tmpfs)
	}
	for _, dns := range s.DNS {
		args = append(args, "--dns", dns)
	}
	for _, network := range s.Networks {
		args = append(args, "--network", network)
	}
	for _, label := range s.Labels {
		args = append(args, "--label", label)
	}
	for _, port := range s.Ports {
		args = append(args, "-p", port)
	}
	env, err := s.EnvVars()
	if err != nil {
		return nil, nil, err
	}
	for _, entry := range env {
		args = append(args, "--env", entry)
	}
	mounts, err := s.mountArgs()
	if err != nil {
		return nil, nil, err
	}
	args = append(args, mounts...)

	// The runtime accepts a single entrypoint executable; any remaining
	// entrypoint elements become leading arguments (exec form).
	positional = []string{s.Image}
	if len(s.Entrypoint) > 0 {
		args = append(args, "--entrypoint", s.Entrypoint[0])
		positional = append(positional, s.Entrypoint[1:]...)
	}
	positional = append(positional, s.Command...)
	positional = append(positional, opts.Extra...)
	return args, positional, nil
}

// Start creates and starts the service container using `container run`,
// retrying once after a registry login if the runtime reports an auth error.
func (s *Service) Start(r Runner, opts RunOptions) error {
	args, err := s.RunArgs(opts)
	if err != nil {
		return err
	}
	if err := s.prepareBindSources(); err != nil {
		return err
	}
	return runContainerWithAuthRetry(r, args, s.Image)
}

// prepareBindSources creates missing bind-mount source directories, as
// Compose does, unless `bind.create_host_path: false` is set, in which case a
// missing source is an error.
func (s *Service) prepareBindSources() error {
	for _, v := range s.Volumes {
		if v.Type != "bind" {
			continue
		}
		path, err := resolveHostPath(v.Source, s.ProjectDir)
		if err != nil {
			return err
		}
		if _, err := os.Stat(path); err == nil {
			continue
		} else if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if v.NoCreateHostPath {
			return fmt.Errorf("bind mount source %s does not exist and create_host_path is false", path)
		}
		log.Printf("Creating missing bind mount source %s\n", path)
		if err := os.MkdirAll(path, 0o755); err != nil {
			return err
		}
	}
	return nil
}

// RestartService stops (if running) and starts the service container,
// creating it if it does not exist yet.
func (s *Service) RestartService(r Runner) error {
	data, err := s.Inspect(r)
	switch {
	case errors.Is(err, ErrContainerNotFound):
		if err := s.EnsureImage(r); err != nil {
			return err
		}
		return s.Start(r, RunOptions{Detach: true})
	case err != nil:
		return err
	}
	if data.Status.State == "running" {
		if err := s.Stop(r); err != nil {
			return err
		}
	}
	return s.StartExisting(r)
}

// Remove deletes the service container.
func (s *Service) Remove(r Runner) error {
	return r.Run("delete", s.Name)
}

// Pull pulls the service image.
func (s *Service) Pull(r Runner) error {
	args := []string{"image", "pull"}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	args = append(args, s.Image)
	return r.Run(args...)
}

// EnsureImage pulls the image according to the service's pull_policy:
// always, never, or missing (the default).
func (s *Service) EnsureImage(r Runner) error {
	switch strings.ToLower(s.PullPolicy) {
	case "always":
		return s.Pull(r)
	case "never":
		if !imageAvailable(r, s.Image) {
			return fmt.Errorf("image %s is not present and pull_policy is never", s.Image)
		}
		return nil
	case "", "missing":
		if !imageAvailable(r, s.Image) {
			return s.Pull(r)
		}
		return nil
	default:
		return fmt.Errorf("unsupported pull_policy %q for service %s", s.PullPolicy, s.Key)
	}
}

// Exec runs a command inside the running service container.
func (s *Service) Exec(r Runner, argv []string) error {
	args := []string{"exec"}
	if isTerminal(os.Stdin) {
		args = append(args, "-i", "-t")
	} else {
		args = append(args, "-i")
	}
	args = append(args, s.Name)
	args = append(args, argv...)
	return r.Run(args...)
}

// Stop stops the service container.
func (s *Service) Stop(r Runner) error {
	args := []string{"stop"}
	if seconds, ok := graceSeconds(s.StopGracePeriod); ok {
		args = append(args, "--time", seconds)
	}
	args = append(args, s.Name)
	return r.Run(args...)
}

// StartExisting starts an already-created, stopped container.
func (s *Service) StartExisting(r Runner) error {
	return r.Run("start", s.Name)
}

// StartAttached starts an already-created, stopped container and waits for it
// to exit, returning an error if it exits with a non-zero status.
func (s *Service) StartAttached(r Runner) error {
	return r.Run("start", "--attach", s.Name)
}

// LogsArgs builds the `container logs` arguments for the service.
func (s *Service) LogsArgs(follow bool, tail int) []string {
	args := []string{"logs"}
	if follow {
		args = append(args, "-f")
	}
	if tail > 0 {
		args = append(args, "-n", strconv.Itoa(tail))
	}
	return append(args, s.Name)
}

// Logs prints or streams the service container's logs to stdout/stderr, or to
// the given writers when they are non-nil.
func (s *Service) Logs(r Runner, follow bool, tail int, stdout, stderr io.Writer) error {
	if stdout == nil && stderr == nil {
		return r.Run(s.LogsArgs(follow, tail)...)
	}
	return r.RunIO(nil, stdout, stderr, s.LogsArgs(follow, tail)...)
}

// EnvVars resolves the service environment from env_file entries overridden by
// inline environment values. Bare entries (e.g. `- KEY`) are passed through so
// the runtime inherits them from the host.
func (s *Service) EnvVars() ([]string, error) {
	type entry struct {
		value string
		bare  bool
	}
	entries := map[string]entry{}
	var order []string
	put := func(key, value string, bare bool) {
		if _, ok := entries[key]; !ok {
			order = append(order, key)
		}
		entries[key] = entry{value: value, bare: bare}
	}

	for _, envFile := range s.EnvFile {
		path := envFile
		if !filepath.IsAbs(path) {
			path = filepath.Join(s.ProjectDir, path)
		}
		values, err := parseEnvFile(path)
		if err != nil {
			return nil, fmt.Errorf("env_file %s: %w", envFile, err)
		}
		keys := make([]string, 0, len(values))
		for key := range values {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			put(key, values[key], false)
		}
	}

	for _, item := range s.Environment {
		key, value, ok := strings.Cut(item, "=")
		if !ok {
			put(item, "", true)
			continue
		}
		put(key, value, false)
	}

	result := make([]string, 0, len(order))
	for _, key := range order {
		e := entries[key]
		if e.bare {
			result = append(result, key)
		} else {
			result = append(result, key+"="+e.value)
		}
	}
	return result, nil
}

func graceSeconds(period string) (string, bool) {
	period = strings.TrimSpace(period)
	if period == "" {
		return "", false
	}
	if duration, err := time.ParseDuration(period); err == nil {
		seconds := int(duration.Seconds())
		if seconds < 0 {
			seconds = 0
		}
		return strconv.Itoa(seconds), true
	}
	if seconds, err := strconv.Atoi(period); err == nil && seconds >= 0 {
		return strconv.Itoa(seconds), true
	}
	return "", false
}

func isTerminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return info.Mode()&os.ModeCharDevice != 0
}

// mountArgs translates service volumes into `--mount` (or `--tmpfs`)
// arguments.
func (s *Service) mountArgs() ([]string, error) {
	mounts := make([]volumeMount, 0, len(s.Volumes))
	var tmpfs []string
	for _, volume := range s.Volumes {
		if volume.Type == "tmpfs" {
			tmpfs = append(tmpfs, "--tmpfs", volume.Target)
			continue
		}
		mount, err := volume.resolve(s.ProjectDir)
		if err != nil {
			return nil, err
		}
		mounts = append(mounts, mount)
	}
	args := tmpfs
	for _, mount := range mounts {
		if coveredFileMount(mount, mounts) {
			continue
		}
		args = append(args, "--mount", mount.String())
	}
	return args, nil
}

// volumeMount is a parsed compose short-syntax volume.
type volumeMount struct {
	Bind     bool
	Source   string // absolute host path for binds; volume name otherwise
	Target   string
	ReadOnly bool
}

func (m volumeMount) String() string {
	kind := "volume"
	if m.Bind {
		kind = "bind"
	}
	out := "type=" + kind
	if m.Source != "" {
		out += ",source=" + m.Source
	}
	out += ",target=" + m.Target
	if m.ReadOnly {
		out += ",readonly"
	}
	return out
}

// translateVolume converts a compose short-syntax volume into the runtime's
// `--mount` format.
func translateVolume(spec, baseDir string) (string, error) {
	v, err := parseVolumeSpec(spec)
	if err != nil {
		return "", err
	}
	mount, err := v.resolve(baseDir)
	if err != nil {
		return "", err
	}
	return mount.String(), nil
}

// resolve converts a bind or volume entry into a volumeMount, resolving
// relative bind sources against baseDir.
func (v ServiceVolume) resolve(baseDir string) (volumeMount, error) {
	mount := volumeMount{Target: v.Target, ReadOnly: v.ReadOnly}
	switch v.Type {
	case "bind":
		abs, err := resolveHostPath(v.Source, baseDir)
		if err != nil {
			return volumeMount{}, err
		}
		mount.Bind = true
		mount.Source = abs
	case "volume":
		mount.Source = v.Source
	default:
		return volumeMount{}, fmt.Errorf("unsupported volume type %q for %s", v.Type, v.Target)
	}
	return mount, nil
}

// coveredFileMount reports whether mount binds a regular file that another
// bind mount already exposes at the same container path. The runtime can only
// bind-mount directories, so such a mount would fail; skipping it gives the
// container the same file. This happens with `.git/:/app/.git` alongside
// `./:/app` in a git worktree, where `.git` is a file.
func coveredFileMount(mount volumeMount, all []volumeMount) bool {
	if !mount.Bind {
		return false
	}
	info, err := os.Stat(mount.Source)
	if err != nil || info.IsDir() {
		return false
	}
	for _, other := range all {
		if !other.Bind || other == mount {
			continue
		}
		rel, err := filepath.Rel(other.Source, mount.Source)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if path.Join(other.Target, filepath.ToSlash(rel)) == path.Clean(mount.Target) &&
			(other.ReadOnly == mount.ReadOnly || !other.ReadOnly) {
			return true
		}
	}
	return false
}

// isBindSource reports whether a volume source refers to a host path rather
// than a named volume. Named volumes are bare names such as "dbdata".
func isBindSource(source string) bool {
	return strings.HasPrefix(source, ".") ||
		strings.HasPrefix(source, "/") ||
		strings.HasPrefix(source, "~")
}

func resolveHostPath(path, baseDir string) (string, error) {
	if strings.HasPrefix(path, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
	}
	if !filepath.IsAbs(path) {
		if baseDir == "" {
			var err error
			baseDir, err = os.Getwd()
			if err != nil {
				return "", err
			}
		}
		path = filepath.Join(baseDir, path)
	}
	return filepath.Abs(path)
}

// imageAvailable reports whether an image is present in the local runtime.
func imageAvailable(r Runner, image string) bool {
	_, err := r.Output("image", "inspect", image)
	return err == nil
}

// splitImageReference splits a reference into repository and tag/digest.
// A digest is indicated by '@'; otherwise the tag follows the last colon, but
// only when that colon appears after the last slash (so registry ports such as
// "localhost:5000/app" are not mistaken for tags).
func splitImageReference(ref string) (repo, version string, isDigest bool) {
	ref = strings.TrimSpace(ref)
	if idx := strings.Index(ref, "@"); idx >= 0 {
		return ref[:idx], ref[idx+1:], true
	}
	slash := strings.LastIndex(ref, "/")
	colon := strings.LastIndex(ref, ":")
	if colon > slash {
		return ref[:colon], ref[colon+1:], false
	}
	return ref, "latest", false
}

// normalizeRepo drops default registry and library path components so that
// "redis:7" and "docker.io/library/redis:7" compare equal.
func normalizeRepo(repo string) string {
	for _, prefix := range []string{"docker.io/", "index.docker.io/", "registry-1.docker.io/"} {
		repo = strings.TrimPrefix(repo, prefix)
	}
	repo = strings.TrimPrefix(repo, "library/")
	return repo
}

// imageDiffers reports whether the image a container was created with differs
// from the one configured, comparing both repository and tag/digest.
func imageDiffers(configured, actual string) bool {
	cfgRepo, cfgVersion, cfgDigest := splitImageReference(configured)
	actRepo, actVersion, actDigest := splitImageReference(actual)
	if cfgDigest != actDigest {
		return true
	}
	return normalizeRepo(cfgRepo) != normalizeRepo(actRepo) || cfgVersion != actVersion
}
