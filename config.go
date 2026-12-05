package main

import (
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
}

// Service is a single compose service.
type Service struct {
	// Key is the raw service name from the compose file (e.g. "db").
	Key string `yaml:"-"`
	// Name is the fully-qualified container name (e.g. "myproject-db").
	Name string `yaml:"-"`
	// ProjectDir is inherited from Config and used to resolve relative paths.
	ProjectDir string `yaml:"-"`

	Image       string             `yaml:"image"`
	Platform    string             `yaml:"platform"`
	Ports       []string           `yaml:"ports"`
	Workdir     string             `yaml:"working_dir"`
	Environment Environment        `yaml:"environment"`
	Command     StringOrStringList `yaml:"command"`
	Entrypoint  StringOrStringList `yaml:"entrypoint"`
	DependsOn   DependsOn          `yaml:"depends_on"`
	Volumes     []string           `yaml:"volumes"`
	Profiles    []string           `yaml:"profiles"`
	Restart     string             `yaml:"restart"`
	Deploy      struct {
		Resources struct {
			Limits struct {
				Memory string `yaml:"memory"`
			} `yaml:"limits"`
		} `yaml:"resources"`
	} `yaml:"deploy"`
}

func getConfig(path string, explicitProject string) (*Config, error) {
	// Load the base compose file into a generic map.
	baseMap, err := loadYAMLToMap(path)
	if err != nil {
		return nil, err
	}

	// Check for an override file and deep-merge if present.
	if override := overridePath(path); override != "" {
		overrideMap, err := loadYAMLToMap(override)
		if err == nil {
			baseMap = deepMerge(baseMap, overrideMap).(map[string]interface{})
		}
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

	projectDir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	config.ProjectDir = projectDir

	project := explicitProject
	if project == "" {
		project = config.Name
	}
	if project == "" {
		project = filepath.Base(projectDir)
	}
	config.Name = project

	for key, service := range config.Services {
		service.Key = key
		service.ProjectDir = projectDir
		service.Name = project + "-" + key
	}
	return &config, nil
}

// loadYAMLToMap decodes a YAML file into a generic map[string]interface{}.
func loadYAMLToMap(path string) (map[string]interface{}, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var m map[string]interface{}
	if err := yaml.NewDecoder(fh).Decode(&m); err != nil {
		return nil, err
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
