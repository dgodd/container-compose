package main

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
)

// EnsureNetworks creates declared, non-external networks that are missing.
func (c *Config) EnsureNetworks(r Runner) error {
	keys := make([]string, 0, len(c.Networks))
	for key := range c.Networks {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		if c.Networks[key].External {
			continue
		}
		name := c.NetworkName(key)
		if resourceExists(r, "network", name) {
			continue
		}
		log.Printf("Creating network %s\n", name)
		if err := r.Run("network", "create", "--label", labelProject+"="+c.Name, name); err != nil {
			return err
		}
	}
	return nil
}

// EnsureVolumes creates declared, non-external volumes that are missing.
func (c *Config) EnsureVolumes(r Runner) error {
	keys := make([]string, 0, len(c.Volumes))
	for key := range c.Volumes {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	for _, key := range keys {
		if c.Volumes[key].External {
			continue
		}
		name := c.VolumeName(key)
		if resourceExists(r, "volume", name) {
			continue
		}
		log.Printf("Creating volume %s\n", name)
		if err := r.Run("volume", "create", "--label", labelProject+"="+c.Name, name); err != nil {
			return err
		}
	}
	return nil
}

func resourceExists(r Runner, kind, name string) bool {
	_, err := r.Output(kind, "inspect", name)
	return err == nil
}

// managedResources lists resources of the given kind ("network" or "volume")
// that are labeled as belonging to this project.
func (c *Config) managedResources(r Runner, kind string) ([]string, error) {
	out, err := r.Output(kind, "list", "--format", "json")
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID            string `json:"id"`
		Configuration struct {
			Name   string            `json:"name"`
			Labels map[string]string `json:"labels"`
		} `json:"configuration"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, fmt.Errorf("parsing %s list: %w", kind, err)
	}

	var names []string
	for _, item := range list {
		if item.Configuration.Labels[labelProject] != c.Name {
			continue
		}
		name := item.Configuration.Name
		if name == "" {
			name = item.ID
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// RemoveNetworks deletes networks labeled as belonging to this project.
func (c *Config) RemoveNetworks(r Runner) error {
	return c.removeResources(r, "network")
}

// RemoveVolumes deletes volumes labeled as belonging to this project.
func (c *Config) RemoveVolumes(r Runner) error {
	return c.removeResources(r, "volume")
}

func (c *Config) removeResources(r Runner, kind string) error {
	names, err := c.managedResources(r, kind)
	if err != nil {
		return err
	}
	failed := false
	for _, name := range names {
		log.Printf("Removing %s %s\n", kind, name)
		if err := r.Run(kind, "delete", name); err != nil {
			log.Println("ERROR:", err)
			failed = true
		}
	}
	if failed {
		return fmt.Errorf("failed to remove one or more %ss", kind)
	}
	return nil
}
