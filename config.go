package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is the subset of a compose file understood by this tool.
type Config struct {
	// Name is the resolved project name used to prefix container names.
	Name string `yaml:"name"`
	// ProjectDir is the directory containing the compose file. Relative paths
	// such as volumes and env_file are resolved against it.
	ProjectDir string `yaml:"-"`
	// Services is keyed by the raw service name from the compose file.
	Services map[string]*Service `yaml:"services"`
	// Networks and Volumes are top-level declarations, keyed by their compose
	// name.
	Networks map[string]NetworkConfig `yaml:"networks"`
	Volumes  map[string]VolumeConfig  `yaml:"volumes"`
}

// NetworkConfig is a top-level network declaration.
type NetworkConfig struct {
	Name     string `yaml:"name"`
	External bool   `yaml:"external"`
}

// VolumeConfig is a top-level volume declaration.
type VolumeConfig struct {
	Name     string `yaml:"name"`
	External bool   `yaml:"external"`
}

// Service is a single compose service.
type Service struct {
	// Key is the raw service name from the compose file (e.g. "db").
	Key string `yaml:"-"`
	// Name is the fully-qualified container name (e.g. "myproject-db").
	Name string `yaml:"-"`
	// ProjectDir is inherited from Config and used to resolve relative paths.
	ProjectDir string `yaml:"-"`
	// Project is the resolved project name (same as Config.Name).
	Project string `yaml:"-"`

	ContainerName string             `yaml:"container_name"`
	Image         string             `yaml:"image"`
	Platform      string             `yaml:"platform"`
	Ports         []string           `yaml:"ports"`
	Workdir       string             `yaml:"working_dir"`
	Environment   Environment        `yaml:"environment"`
	EnvFile       StringOrStringList `yaml:"env_file"`
	Command       ShellCommand       `yaml:"command"`
	Entrypoint    ShellCommand       `yaml:"entrypoint"`
	DependsOn     DependsOn          `yaml:"depends_on"`
	Volumes       []string           `yaml:"volumes"`
	Profiles      []string           `yaml:"profiles"`
	Restart       string             `yaml:"restart"`
	PullPolicy    string             `yaml:"pull_policy"`

	// Process options
	User       string             `yaml:"user"`
	Hostname   string             `yaml:"hostname"`
	Init       bool               `yaml:"init"`
	ReadOnly   bool               `yaml:"read_only"`
	ShmSize    string             `yaml:"shm_size"`
	Tmpfs      StringOrStringList `yaml:"tmpfs"`
	CapAdd     StringOrStringList `yaml:"cap_add"`
	CapDrop    StringOrStringList `yaml:"cap_drop"`
	Privileged bool               `yaml:"privileged"`

	// Network options
	DNS        StringOrStringList `yaml:"dns"`
	ExtraHosts StringOrStringList `yaml:"extra_hosts"`
	Networks   StringOrStringList `yaml:"networks"`

	// Other
	Labels          Environment `yaml:"labels"`
	StopGracePeriod string      `yaml:"stop_grace_period"`

	Deploy struct {
		Resources struct {
			Limits struct {
				Memory string `yaml:"memory"`
				Cpus   string `yaml:"cpus"`
			} `yaml:"limits"`
		} `yaml:"resources"`
	} `yaml:"deploy"`
}

func getConfig(path string, explicitProject string) (*Config, error) {
	projectDir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}

	// Build the variable environment from .env and the process environment
	// (the process environment takes precedence).
	env := composeEnv(projectDir)

	// Load the base compose file into a generic map.
	baseMap, err := loadYAMLToMap(path, env)
	if err != nil {
		return nil, err
	}

	// Check for an override file and deep-merge if present.
	if override := overridePath(path); override != "" {
		overrideMap, err := loadYAMLToMap(override, env)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", override, err)
		}
		baseMap = deepMerge(baseMap, overrideMap).(map[string]interface{})
	}

	// Decode the merged map into Config.
	merged, err := yaml.Marshal(baseMap)
	if err != nil {
		return nil, err
	}
	var config Config
	if err := yaml.Unmarshal(merged, &config); err != nil {
		return nil, err
	}
	config.ProjectDir = projectDir

	// Project name precedence: explicit flag, COMPOSE_PROJECT_NAME, top-level
	// name, then the compose file's directory name.
	project := explicitProject
	if project == "" {
		project = os.Getenv("COMPOSE_PROJECT_NAME")
	}
	if project == "" {
		project = config.Name
	}
	if project == "" {
		project = filepath.Base(projectDir)
	}
	config.Name = sanitizeProjectName(project)

	for key, service := range config.Services {
		service.Key = key
		service.Project = config.Name
		service.ProjectDir = projectDir
		if service.ContainerName != "" {
			service.Name = service.ContainerName
		} else {
			service.Name = config.Name + "-" + key
		}
		for i, network := range service.Networks {
			service.Networks[i] = config.NetworkName(network)
		}
		for i, volume := range service.Volumes {
			service.Volumes[i] = config.resolveVolumeSpec(volume)
		}
	}
	return &config, nil
}

// NetworkName resolves a service's network reference to the runtime network
// name. Undeclared references are passed through unchanged.
func (c *Config) NetworkName(key string) string {
	cfg, ok := c.Networks[key]
	if !ok {
		return key
	}
	if cfg.Name != "" {
		return cfg.Name
	}
	if cfg.External {
		return key
	}
	return c.Name + "_" + key
}

// VolumeName resolves a top-level volume name to the runtime volume name.
// Undeclared references are passed through unchanged.
func (c *Config) VolumeName(key string) string {
	cfg, ok := c.Volumes[key]
	if !ok {
		return key
	}
	if cfg.Name != "" {
		return cfg.Name
	}
	if cfg.External {
		return key
	}
	return c.Name + "_" + key
}

// resolveVolumeSpec rewrites the source of a named volume to its resolved
// runtime name. Bind mounts and undeclared volumes are left alone.
func (c *Config) resolveVolumeSpec(spec string) string {
	parts := strings.Split(spec, ":")
	if len(parts) < 2 {
		return spec
	}
	source := parts[0]
	if isBindSource(source) {
		return spec
	}
	if _, ok := c.Volumes[source]; !ok {
		return spec
	}
	parts[0] = c.VolumeName(source)
	return strings.Join(parts, ":")
}

// loadYAMLToMap reads a YAML file, expands ${VAR} references, and decodes it
// into a generic map[string]interface{}.
func loadYAMLToMap(path string, env map[string]string) (map[string]interface{}, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	expanded, err := interpolate(string(data), env)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var m map[string]interface{}
	if err := yaml.Unmarshal([]byte(expanded), &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

// overridePath returns the path to an override file if one exists alongside the base file.
// It checks both known filenames and both .yml / .yaml extensions:
//
//	<base-stem>.override<ext>
//
// where ext is first the base extension, then the alternate (.yml / .yaml)
// and for the alternate compose stem as well.
// Returns "" when no override file is found.
func overridePath(base string) string {
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	altExt := alternateYAMLExt(ext)
	altStem := alternateComposeStem(stem)

	candidates := []string{
		stem + ".override" + ext,
		stem + ".override" + altExt,
	}
	if altStem != "" {
		candidates = append(candidates,
			altStem+".override"+ext,
			altStem+".override"+altExt,
		)
	}

	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// alternateYAMLExt returns the alternate YAML extension (.yml / .yaml).
func alternateYAMLExt(ext string) string {
	switch ext {
	case ".yml":
		return ".yaml"
	case ".yaml":
		return ".yml"
	default:
		return ext
	}
}

// alternateComposeStem returns the alternate stem name for a compose file stem.
// e.g. "docker-compose" <-> "compose", otherwise "".
func alternateComposeStem(stem string) string {
	base := filepath.Base(stem)
	switch base {
	case "docker-compose":
		return filepath.Join(filepath.Dir(stem), "compose")
	case "compose":
		return filepath.Join(filepath.Dir(stem), "docker-compose")
	default:
		return ""
	}
}

// deepMerge merges src into dst and returns the result.
// Slices are replaced, maps are merged recursively, scalars are overwritten.
func deepMerge(dst, src interface{}) interface{} {
	switch src := src.(type) {
	case map[string]interface{}:
		dstMap, ok := dst.(map[string]interface{})
		if !ok {
			// dst is not a map; src wins
			return src
		}
		for k, v := range src {
			dstMap[k] = deepMerge(dstMap[k], v)
		}
		return dstMap
	default:
		// Scalars and slices: src wins
		return src
	}
}

// Environment is a list of KEY=VALUE entries, populated from either the array
// or the mapping form of a compose field.
type Environment []string

// ShellCommand is a `command` or `entrypoint`: an exec-form array is used
// as-is, and a string is split into words with shell quoting rules, as
// Docker Compose does.
type ShellCommand []string

func (c *ShellCommand) UnmarshalYAML(value *yaml.Node) error {
	var single string
	if err := value.Decode(&single); err == nil {
		words, err := shellSplit(single)
		if err != nil {
			return err
		}
		*c = words
		return nil
	}
	var list []string
	if err := value.Decode(&list); err != nil {
		return fmt.Errorf("expected a string or array of strings")
	}
	*c = list
	return nil
}

// shellSplit splits s into words like a POSIX shell, honouring single
// quotes, double quotes, and backslash escapes. It does no expansion.
func shellSplit(s string) ([]string, error) {
	var words []string
	var word strings.Builder
	inWord := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			end := strings.IndexByte(s[i+1:], '\'')
			if end < 0 {
				return nil, fmt.Errorf("unterminated single quote in %q", s)
			}
			word.WriteString(s[i+1 : i+1+end])
			i += end + 1
			inWord = true
		case c == '"':
			i++
			for ; i < len(s) && s[i] != '"'; i++ {
				// Inside double quotes a backslash only escapes these.
				if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\"\\$`", s[i+1]) >= 0 {
					i++
				}
				word.WriteByte(s[i])
			}
			if i >= len(s) {
				return nil, fmt.Errorf("unterminated double quote in %q", s)
			}
			inWord = true
		case c == '\\' && i+1 < len(s):
			i++
			word.WriteByte(s[i])
			inWord = true
		case c == ' ' || c == '\t' || c == '\n':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		default:
			word.WriteByte(c)
			inWord = true
		}
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, nil
}

// StringOrStringList accepts a YAML string, an array of strings, or a mapping
// (whose keys are used). Mappings are particularly handy for fields such as
// `networks` that can take either shape.
type StringOrStringList []string

func (s *StringOrStringList) UnmarshalYAML(value *yaml.Node) error {
	var single string
	if err := value.Decode(&single); err == nil {
		*s = []string{single}
		return nil
	}
	var list []string
	if err := value.Decode(&list); err == nil {
		*s = list
		return nil
	}
	var m map[string]interface{}
	if err := value.Decode(&m); err == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		*s = keys
		return nil
	}
	return fmt.Errorf("expected a string, array of strings, or mapping")
}

func (e *Environment) UnmarshalYAML(value *yaml.Node) error {
	// Try array format: ["KEY=VALUE", ...]
	var arr []string
	if err := value.Decode(&arr); err == nil {
		*e = arr
		return nil
	}

	// Try hash format: {KEY: VALUE, ...}
	var m map[string]interface{}
	if err := value.Decode(&m); err == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var result []string
		for _, k := range keys {
			switch val := m[k].(type) {
			case nil:
				result = append(result, k)
			default:
				result = append(result, k+"="+fmt.Sprint(val))
			}
		}
		*e = result
		return nil
	}

	return fmt.Errorf("environment must be an array of KEY=VALUE strings or a mapping")
}

// DependsOn accepts both the short list form and the long mapping form of
// `depends_on`. Only the dependency names are retained: startup ordering is
// supported, but health conditions are not (all dependencies are treated as
// service_started).
type DependsOn []string

func (d *DependsOn) UnmarshalYAML(value *yaml.Node) error {
	var list []string
	if err := value.Decode(&list); err == nil {
		*d = list
		return nil
	}
	var m map[string]interface{}
	if err := value.Decode(&m); err == nil {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		*d = keys
		return nil
	}
	return fmt.Errorf("depends_on must be a list of service names or a mapping")
}

// sortedServices returns services in dependency order (dependencies first).
func sortedServices(config *Config) []*Service {
	// Iterate in sorted key order so the result is deterministic.
	keys := make([]string, 0, len(config.Services))
	for key := range config.Services {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	inDegree := make(map[string]int)
	dependents := make(map[string][]string) // dependency -> services that depend on it

	for _, key := range keys {
		if _, ok := inDegree[key]; !ok {
			inDegree[key] = 0
		}
		for _, dep := range config.Services[key].DependsOn {
			// Ignore references to services not present (e.g. disabled profiles).
			if _, ok := config.Services[dep]; !ok {
				continue
			}
			inDegree[key]++
			dependents[dep] = append(dependents[dep], key)
		}
	}

	// Seed the queue with services that have no dependencies.
	var queue []string
	for _, key := range keys {
		if inDegree[key] == 0 {
			queue = append(queue, key)
		}
	}

	var sorted []*Service
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		sorted = append(sorted, config.Services[key])
		for _, dependent := range dependents[key] {
			inDegree[dependent]--
			if inDegree[dependent] == 0 {
				queue = append(queue, dependent)
			}
		}
	}

	// Append any services left over (e.g. circular dependencies) at the end.
	for _, key := range keys {
		found := false
		for _, s := range sorted {
			if s.Key == key {
				found = true
				break
			}
		}
		if !found {
			sorted = append(sorted, config.Services[key])
		}
	}

	return sorted
}

// servicesByProfile filters the sorted service list to only those matching at
// least one active profile. Services with no profiles are always included.
func servicesByProfile(config *Config, activeProfiles []string) []*Service {
	all := sortedServices(config)
	var filtered []*Service
	for _, svc := range all {
		if profileEnabled(svc.Profiles, activeProfiles) {
			filtered = append(filtered, svc)
		}
	}
	return filtered
}

// profileEnabled returns true if the service should be included.
// A service with no profiles is always included.
// Otherwise, at least one of its profiles must be in the active set.
func profileEnabled(serviceProfiles, activeProfiles []string) bool {
	if len(serviceProfiles) == 0 {
		return true
	}
	for _, sp := range serviceProfiles {
		for _, ap := range activeProfiles {
			if sp == ap {
				return true
			}
		}
	}
	return false
}

// composeEnv builds the variable environment used for ${VAR} interpolation:
// values from .env (in the project directory) overlaid with the process
// environment.
func composeEnv(projectDir string) map[string]string {
	env := map[string]string{}
	if values, err := parseEnvFileIfExists(filepath.Join(projectDir, ".env")); err == nil {
		for k, v := range values {
			env[k] = v
		}
	}
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			env[k] = v
		}
	}
	return env
}

func parseEnvFileIfExists(path string) (map[string]string, error) {
	values, err := parseEnvFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return values, err
}

// parseEnvFile parses a KEY=VALUE file, ignoring blank lines and # comments.
// It accepts an optional `export ` prefix and matching single or double quotes.
func parseEnvFile(path string) (map[string]string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	values := map[string]string{}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		values[key] = unquoteEnvValue(strings.TrimSpace(value))
	}
	return values, nil
}

func unquoteEnvValue(value string) string {
	if len(value) >= 2 {
		quote := value[0]
		if (quote == '\'' || quote == '"') && value[len(value)-1] == quote {
			inner := value[1 : len(value)-1]
			if quote == '"' {
				inner = strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\"`, `"`, `\\`, `\`).Replace(inner)
			}
			return inner
		}
	}
	// Strip an inline comment that follows whitespace.
	if idx := strings.Index(value, " #"); idx >= 0 {
		return strings.TrimSpace(value[:idx])
	}
	return value
}

// interpolate expands ${VAR} and $VAR references using env. It supports the
// Compose operators `:-`, `-`, `:?`, `?`, `:+`, and `+`, and `$$` escapes.
func interpolate(input string, env map[string]string) (string, error) {
	var b strings.Builder
	for i := 0; i < len(input); {
		if input[i] != '$' {
			b.WriteByte(input[i])
			i++
			continue
		}
		if i+1 >= len(input) {
			b.WriteByte('$')
			break
		}
		switch next := input[i+1]; {
		case next == '$':
			b.WriteByte('$')
			i += 2
		case next == '{':
			end := strings.IndexByte(input[i+2:], '}')
			if end < 0 {
				b.WriteString(input[i:])
				i = len(input)
				continue
			}
			expr := input[i+2 : i+2+end]
			value, err := evalInterpolation(expr, env)
			if err != nil {
				return "", err
			}
			b.WriteString(value)
			i += 2 + end + 1
		default:
			j := i + 1
			for j < len(input) && isEnvNameChar(input[j], j == i+1) {
				j++
			}
			if j == i+1 {
				b.WriteByte('$')
				i++
				continue
			}
			b.WriteString(env[input[i+1:j]])
			i = j
		}
	}
	return b.String(), nil
}

func evalInterpolation(expr string, env map[string]string) (string, error) {
	name, op, arg := splitInterpolationExpr(expr)
	value, set := env[name]
	switch op {
	case ":-":
		if !set || value == "" {
			return arg, nil
		}
	case "-":
		if !set {
			return arg, nil
		}
	case ":?", "?":
		missing := !set || (op == ":?" && value == "")
		if missing {
			if arg == "" {
				return "", fmt.Errorf("required variable %s is missing a value", name)
			}
			return "", fmt.Errorf("required variable %s: %s", name, arg)
		}
	case ":+":
		if set && value != "" {
			return arg, nil
		}
		return "", nil
	case "+":
		if set {
			return arg, nil
		}
		return "", nil
	}
	return value, nil
}

func splitInterpolationExpr(expr string) (name, op, arg string) {
	for _, candidate := range []string{":-", ":?", ":+"} {
		if idx := strings.Index(expr, candidate); idx >= 0 {
			return expr[:idx], candidate, expr[idx+len(candidate):]
		}
	}
	for _, candidate := range []string{"-", "?", "+"} {
		if idx := strings.Index(expr, candidate); idx >= 0 {
			return expr[:idx], candidate, expr[idx+1:]
		}
	}
	return expr, "", ""
}

func isEnvNameChar(c byte, first bool) bool {
	if c == '_' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') {
		return true
	}
	return !first && c >= '0' && c <= '9'
}

// sanitizeProjectName lowercases a project name and replaces characters that
// are not valid in container names.
func sanitizeProjectName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	result := strings.Trim(b.String(), "-")
	if result == "" {
		return "default"
	}
	return result
}

// PrintableYAML renders the resolved configuration (after interpolation,
// overrides, and name resolution) for the `config` command.
func (c *Config) PrintableYAML() ([]byte, error) {
	services := map[string]interface{}{}
	for key, svc := range c.Services {
		data, err := yaml.Marshal(svc)
		if err != nil {
			return nil, err
		}
		var entry map[string]interface{}
		if err := yaml.Unmarshal(data, &entry); err != nil {
			return nil, err
		}
		entry["container_name"] = svc.Name
		services[key] = stripEmpty(entry)
	}
	out := map[string]interface{}{
		"name":     c.Name,
		"services": services,
	}
	if len(c.Networks) > 0 {
		out["networks"] = c.Networks
	}
	if len(c.Volumes) > 0 {
		out["volumes"] = c.Volumes
	}
	return yaml.Marshal(out)
}

// stripEmpty removes empty scalars, slices, and maps so printed config stays
// readable. Booleans set to false are also dropped, matching zero-value
// semantics.
func stripEmpty(v interface{}) interface{} {
	switch v := v.(type) {
	case map[string]interface{}:
		out := map[string]interface{}{}
		for key, value := range v {
			cleaned := stripEmpty(value)
			if isEmptyValue(cleaned) {
				continue
			}
			out[key] = cleaned
		}
		return out
	case []interface{}:
		out := make([]interface{}, 0, len(v))
		for _, item := range v {
			cleaned := stripEmpty(item)
			if isEmptyValue(cleaned) {
				continue
			}
			out = append(out, cleaned)
		}
		return out
	default:
		return v
	}
}

func isEmptyValue(v interface{}) bool {
	switch v := v.(type) {
	case nil:
		return true
	case string:
		return v == ""
	case bool:
		return !v
	case []interface{}:
		return len(v) == 0
	case map[string]interface{}:
		return len(v) == 0
	}
	return false
}
func (c *Config) Warnings() []string {
	keys := make([]string, 0, len(c.Services))
	for key := range c.Services {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	var warnings []string
	for _, key := range keys {
		svc := c.Services[key]
		if svc.Restart != "" {
			warnings = append(warnings, fmt.Sprintf("service %s: restart policy %q is not supported by the container runtime and will be ignored", key, svc.Restart))
		}
		if svc.Hostname != "" {
			warnings = append(warnings, fmt.Sprintf("service %s: hostname is not supported by the container runtime and will be ignored", key))
		}
		if svc.Privileged {
			warnings = append(warnings, fmt.Sprintf("service %s: privileged mode is not supported by the container runtime and will be ignored", key))
		}
		if len(svc.ExtraHosts) > 0 {
			warnings = append(warnings, fmt.Sprintf("service %s: extra_hosts is not supported by the container runtime and will be ignored", key))
		}
	}
	return warnings
}
