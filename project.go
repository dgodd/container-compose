package main

import (
	"encoding/json"
	"fmt"
	"sort"
)

// ContainerSummary is a container belonging to this project, derived from
// `container list`.
type ContainerSummary struct {
	Name    string
	Service string
	State   string
	Image   string
	Labels  map[string]string
}

// ProjectContainers returns every container labeled as belonging to this
// project, including stopped containers and orphans.
func (c *Config) ProjectContainers(r Runner) ([]ContainerSummary, error) {
	out, err := r.Output("list", "--all", "--format", "json")
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID            string `json:"id"`
		Configuration struct {
			ID     string             `json:"id"`
			Labels map[string]string  `json:"labels"`
			Image  InspectConfigImage `json:"image"`
		} `json:"configuration"`
		Status InspectStatus `json:"status"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parsing container list: %w", err)
	}

	var containers []ContainerSummary
	for _, item := range list {
		labels := item.Configuration.Labels
		if labels[labelProject] != c.Name {
			continue
		}
		name := item.Configuration.ID
		if name == "" {
			name = item.ID
		}
		containers = append(containers, ContainerSummary{
			Name:    name,
			Service: labels[labelService],
			State:   item.Status.State,
			Image:   item.Configuration.Image.Reference,
			Labels:  labels,
		})
	}
	sort.Slice(containers, func(i, j int) bool { return containers[i].Name < containers[j].Name })
	return containers, nil
}

// OrphanContainers returns project containers whose service is not defined in
// the compose file (or whose service label is missing).
func (c *Config) OrphanContainers(r Runner) ([]ContainerSummary, error) {
	containers, err := c.ProjectContainers(r)
	if err != nil {
		return nil, err
	}
	var orphans []ContainerSummary
	for _, container := range containers {
		if _, ok := c.Services[container.Service]; container.Service != "" && ok {
			continue
		}
		orphans = append(orphans, container)
	}
	return orphans, nil
}

// Remove stops (if running) and deletes the container.
func (c ContainerSummary) Remove(r Runner) error {
	if c.State == "running" {
		if err := r.Run("stop", c.Name); err != nil {
			return err
		}
	}
	return r.Run("delete", c.Name)
}
