package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Network is a network attachment reported by `container inspect`.
type Network struct {
	Address  string `json:"address"`
	Gateway  string `json:"gateway"`
	Hostname string `json:"hostname"`
	Network  string `json:"network"`
}

// InspectConfigImage is the image section of `container inspect` output.
type InspectConfigImage struct {
	Reference string `json:"reference"`
}

// InspectConfiguration is the configuration section of `container inspect` output.
type InspectConfiguration struct {
	Image InspectConfigImage `json:"image"`
}

// InspectData is the subset of `container inspect` output used by this tool.
type InspectData struct {
	Status        string               `json:"status"`
	Networks      []Network            `json:"networks"`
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

// RunArgs builds the argument list for `container run`.
func (s *Service) RunArgs(detach bool, extra []string) ([]string, error) {
	args := []string{"run", "--name", s.Name, "--rm"}
	if detach {
		args = append(args, "--detach")
	}
	if s.Platform != "" {
		args = append(args, "--platform", s.Platform)
	}
	if s.Workdir != "" {
		args = append(args, "--workdir", s.Workdir)
	}
	if s.Deploy.Resources.Limits.Memory != "" {
		args = append(args, "--memory", s.Deploy.Resources.Limits.Memory)
	}
	for _, port := range s.Ports {
		args = append(args, "-p", port)
	}
	for _, env := range s.Environment {
		args = append(args, "--env", env)
	}
	mounts, err := s.mountArgs()
	if err != nil {
		return nil, err
	}
	args = append(args, mounts...)

	// The runtime accepts a single entrypoint executable; any remaining
	// entrypoint elements become leading arguments (exec form).
	var leading []string
	if len(s.Entrypoint) > 0 {
		args = append(args, "--entrypoint", s.Entrypoint[0])
		leading = append(leading, s.Entrypoint[1:]...)
	}

	args = append(args, s.Image)
	args = append(args, leading...)
	args = append(args, s.Command...)
	args = append(args, extra...)
	return args, nil
}

// Start creates and starts the service container using `container run`.
func (s *Service) Start(r Runner, detach bool, extra []string) error {
	args, err := s.RunArgs(detach, extra)
	if err != nil {
		return err
	}
	return r.Run(args...)
}

// Stop stops the service container.
func (s *Service) Stop(r Runner) error {
	return r.Run("stop", s.Name)
}

// StartExisting starts an already-created, stopped container.
func (s *Service) StartExisting(r Runner) error {
	return r.Run("start", s.Name)
}

// Logs prints or streams the service container's logs.
func (s *Service) Logs(r Runner, follow bool, tail int) error {
	args := []string{"logs"}
	if follow {
		args = append(args, "-f")
	}
	if tail > 0 {
		args = append(args, "-n", fmt.Sprintf("%d", tail))
	}
	args = append(args, s.Name)
	return r.Run(args...)
}

// mountArgs translates compose volume specs into `--mount` arguments.
func (s *Service) mountArgs() ([]string, error) {
	var args []string
	for _, volume := range s.Volumes {
		mount, err := translateVolume(volume, s.ProjectDir)
		if err != nil {
			return nil, err
		}
		args = append(args, "--mount", mount)
	}
	return args, nil
}

// translateVolume converts a compose short-syntax volume into the runtime's
// `--mount` format. Named volumes are preserved; relative bind-mount sources
// are resolved against baseDir.
func translateVolume(spec, baseDir string) (string, error) {
	parts := strings.Split(spec, ":")
	var source, target, mode string
	switch len(parts) {
	case 1:
		// Anonymous volume: container path only.
		return "type=volume,target=" + strings.TrimSpace(parts[0]), nil
	case 2:
		source, target = parts[0], parts[1]
	default:
		source, target = parts[0], parts[1]
		mode = strings.Join(parts[2:], ":")
	}
	target = strings.TrimSpace(target)
	if target == "" {
		return "", fmt.Errorf("invalid volume %q: missing container target", spec)
	}
	readonly := ""
	for _, opt := range strings.Split(mode, ",") {
		if strings.TrimSpace(opt) == "ro" {
			readonly = ",readonly"
		}
	}
	if isBindSource(source) {
		abs, err := resolveHostPath(source, baseDir)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("type=bind,source=%s,target=%s%s", abs, target, readonly), nil
	}
	return fmt.Sprintf("type=volume,source=%s,target=%s%s", strings.TrimSpace(source), target, readonly), nil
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
