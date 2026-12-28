package main

import (
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// PortList holds port mappings in the runtime's short form
// ("[host_ip:]published:target[/protocol]"). It accepts both the compose
// short syntax (strings or bare numbers) and the long mapping syntax.
type PortList []string

type longPort struct {
	Target    string `yaml:"target"`
	Published string `yaml:"published"`
	HostIP    string `yaml:"host_ip"`
	Protocol  string `yaml:"protocol"`
	Mode      string `yaml:"mode"`
	Name      string `yaml:"name"`
	AppProto  string `yaml:"app_protocol"`
}

func (p *PortList) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: ports must be a list", value.Line)
	}
	ports := make(PortList, 0, len(value.Content))
	for _, item := range value.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			ports = append(ports, item.Value)
		case yaml.MappingNode:
			var lp longPort
			if err := item.Decode(&lp); err != nil {
				return err
			}
			port, err := lp.shortForm()
			if err != nil {
				return fmt.Errorf("line %d: %w", item.Line, err)
			}
			ports = append(ports, port)
		default:
			return fmt.Errorf("line %d: a port must be a string or a mapping", item.Line)
		}
	}
	*p = ports
	return nil
}

func (lp longPort) shortForm() (string, error) {
	if lp.Target == "" {
		return "", fmt.Errorf("long-form port is missing target")
	}
	var b strings.Builder
	if lp.Published != "" {
		if lp.HostIP != "" {
			b.WriteString(lp.HostIP + ":")
		}
		b.WriteString(lp.Published + ":")
	}
	b.WriteString(lp.Target)
	if proto := strings.ToLower(lp.Protocol); proto != "" && proto != "tcp" {
		b.WriteString("/" + proto)
	}
	return b.String(), nil
}

// ServiceVolume is one entry of a service's `volumes`, in either syntax.
type ServiceVolume struct {
	// Type is "bind", "volume" or "tmpfs".
	Type string
	// Source is a host path (bind) or volume name (volume); empty for
	// anonymous volumes and tmpfs.
	Source   string
	Target   string
	ReadOnly bool
}

// VolumeList accepts the compose short syntax ("src:target[:ro]") and the
// long mapping syntax for service volumes.
type VolumeList []ServiceVolume

type longVolume struct {
	Type     string `yaml:"type"`
	Source   string `yaml:"source"`
	Target   string `yaml:"target"`
	ReadOnly bool   `yaml:"read_only"`
}

func (l *VolumeList) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind != yaml.SequenceNode {
		return fmt.Errorf("line %d: volumes must be a list", value.Line)
	}
	volumes := make(VolumeList, 0, len(value.Content))
	for _, item := range value.Content {
		switch item.Kind {
		case yaml.ScalarNode:
			v, err := parseVolumeSpec(item.Value)
			if err != nil {
				return fmt.Errorf("line %d: %w", item.Line, err)
			}
			volumes = append(volumes, v)
		case yaml.MappingNode:
			var lv longVolume
			if err := item.Decode(&lv); err != nil {
				return err
			}
			v, err := lv.volume()
			if err != nil {
				return fmt.Errorf("line %d: %w", item.Line, err)
			}
			volumes = append(volumes, v)
		default:
			return fmt.Errorf("line %d: a volume must be a string or a mapping", item.Line)
		}
	}
	*l = volumes
	return nil
}

func (lv longVolume) volume() (ServiceVolume, error) {
	v := ServiceVolume{
		Type:     strings.ToLower(strings.TrimSpace(lv.Type)),
		Source:   strings.TrimSpace(lv.Source),
		Target:   strings.TrimSpace(lv.Target),
		ReadOnly: lv.ReadOnly,
	}
	if v.Target == "" {
		return v, fmt.Errorf("long-form volume is missing target")
	}
	switch v.Type {
	case "":
		v.Type = "volume"
		if isBindSource(v.Source) {
			v.Type = "bind"
		}
	case "bind":
		if v.Source == "" {
			return v, fmt.Errorf("bind volume for %s is missing source", v.Target)
		}
	case "volume":
	case "tmpfs":
		if v.Source != "" {
			return v, fmt.Errorf("tmpfs volume for %s must not have a source", v.Target)
		}
	default:
		return v, fmt.Errorf("unsupported volume type %q", lv.Type)
	}
	return v, nil
}

// parseVolumeSpec parses the compose short volume syntax.
func parseVolumeSpec(spec string) (ServiceVolume, error) {
	parts := strings.Split(spec, ":")
	if len(parts) == 1 {
		// Anonymous volume: container path only.
		return ServiceVolume{Type: "volume", Target: strings.TrimSpace(parts[0])}, nil
	}
	v := ServiceVolume{
		Source: strings.TrimSpace(parts[0]),
		Target: strings.TrimSpace(parts[1]),
	}
	if v.Target == "" {
		return v, fmt.Errorf("invalid volume %q: missing container target", spec)
	}
	for _, opt := range strings.Split(strings.Join(parts[2:], ":"), ",") {
		if strings.TrimSpace(opt) == "ro" {
			v.ReadOnly = true
		}
	}
	v.Type = "volume"
	if isBindSource(v.Source) {
		v.Type = "bind"
	}
	return v, nil
}

// MarshalYAML prints the short syntax when it round-trips unambiguously,
// and the long syntax otherwise.
func (v ServiceVolume) MarshalYAML() (interface{}, error) {
	short := v.Type == "volume" || (v.Type == "bind" && isBindSource(v.Source))
	if !short {
		m := map[string]interface{}{"type": v.Type, "target": v.Target}
		if v.Source != "" {
			m["source"] = v.Source
		}
		if v.ReadOnly {
			m["read_only"] = true
		}
		return m, nil
	}
	spec := v.Target
	if v.Source != "" {
		spec = v.Source + ":" + v.Target
	}
	if v.ReadOnly {
		spec += ":ro"
	}
	return spec, nil
}

// Dependency conditions supported by `depends_on`.
const (
	conditionStarted   = "service_started"
	conditionHealthy   = "service_healthy"
	conditionCompleted = "service_completed_successfully"
)

// Dependency is one entry of `depends_on`.
type Dependency struct {
	Service   string
	Condition string
}

// DependsOn accepts both the short list form and the long mapping form of
// `depends_on`.
type DependsOn []Dependency

// Names returns the dependency service names.
func (d DependsOn) Names() []string {
	names := make([]string, len(d))
	for i, dep := range d {
		names[i] = dep.Service
	}
	return names
}

func (d *DependsOn) UnmarshalYAML(value *yaml.Node) error {
	var list []string
	if err := value.Decode(&list); err == nil {
		deps := make(DependsOn, len(list))
		for i, name := range list {
			deps[i] = Dependency{Service: name, Condition: conditionStarted}
		}
		*d = deps
		return nil
	}
	var m map[string]*struct {
		Condition string `yaml:"condition"`
	}
	if err := value.Decode(&m); err != nil {
		return fmt.Errorf("depends_on must be a list of service names or a mapping")
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	deps := make(DependsOn, 0, len(keys))
	for _, key := range keys {
		condition := conditionStarted
		if opts := m[key]; opts != nil && opts.Condition != "" {
			condition = opts.Condition
		}
		switch condition {
		case conditionStarted, conditionHealthy, conditionCompleted:
		default:
			return fmt.Errorf("depends_on %s: unsupported condition %q", key, condition)
		}
		deps = append(deps, Dependency{Service: key, Condition: condition})
	}
	*d = deps
	return nil
}

// MarshalYAML prints the short list form unless a non-default condition is set.
func (d DependsOn) MarshalYAML() (interface{}, error) {
	long := false
	for _, dep := range d {
		if dep.Condition != "" && dep.Condition != conditionStarted {
			long = true
		}
	}
	if !long {
		return d.Names(), nil
	}
	m := map[string]interface{}{}
	for _, dep := range d {
		condition := dep.Condition
		if condition == "" {
			condition = conditionStarted
		}
		m[dep.Service] = map[string]string{"condition": condition}
	}
	return m, nil
}

// HealthTest is a healthcheck `test`: a string (run with a shell) or a list
// starting with NONE, CMD or CMD-SHELL.
type HealthTest []string

func (h *HealthTest) UnmarshalYAML(value *yaml.Node) error {
	var single string
	if err := value.Decode(&single); err == nil {
		*h = HealthTest{"CMD-SHELL", single}
		return nil
	}
	var list []string
	if err := value.Decode(&list); err != nil {
		return fmt.Errorf("healthcheck test must be a string or a list")
	}
	*h = list
	return nil
}

// Healthcheck is a service healthcheck. It is evaluated by this tool (via
// `container exec`) when another service depends on it with
// `condition: service_healthy`.
type Healthcheck struct {
	Test          HealthTest `yaml:"test"`
	Interval      string     `yaml:"interval"`
	Timeout       string     `yaml:"timeout"`
	Retries       *int       `yaml:"retries"`
	StartPeriod   string     `yaml:"start_period"`
	StartInterval string     `yaml:"start_interval"`
	Disable       bool       `yaml:"disable"`
}
