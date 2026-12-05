package main

import (
	"errors"
	"reflect"
	"testing"
)

func TestEnsureNetworksAndVolumes(t *testing.T) {
	config := &Config{
		Name: "proj",
		Networks: map[string]NetworkConfig{
			"backend":  {},
			"external": {External: true},
		},
		Volumes: map[string]VolumeConfig{
			"dbdata": {},
		},
	}

	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return nil, errors.New("not found")
	}}
	if err := config.EnsureNetworks(r); err != nil {
		t.Fatalf("EnsureNetworks: %v", err)
	}
	wantNetwork := []string{"network", "create", "--label", labelProject + "=proj", "proj_backend"}
	if len(r.runCalls) != 1 || !reflect.DeepEqual(r.runCalls[0], wantNetwork) {
		t.Fatalf("got %v, want [%v]", r.runCalls, wantNetwork)
	}

	if err := config.EnsureVolumes(r); err != nil {
		t.Fatalf("EnsureVolumes: %v", err)
	}
	wantVolume := []string{"volume", "create", "--label", labelProject + "=proj", "proj_dbdata"}
	if len(r.runCalls) != 2 || !reflect.DeepEqual(r.runCalls[1], wantVolume) {
		t.Fatalf("got %v, want volume create %v", r.runCalls, wantVolume)
	}
}

func TestEnsureResourcesSkipsExisting(t *testing.T) {
	config := &Config{
		Name:     "proj",
		Networks: map[string]NetworkConfig{"backend": {}},
		Volumes:  map[string]VolumeConfig{"dbdata": {}},
	}
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		return []byte(`[]`), nil
	}}
	if err := config.EnsureNetworks(r); err != nil {
		t.Fatalf("EnsureNetworks: %v", err)
	}
	if err := config.EnsureVolumes(r); err != nil {
		t.Fatalf("EnsureVolumes: %v", err)
	}
	if len(r.runCalls) != 0 {
		t.Fatalf("expected no creates, got %v", r.runCalls)
	}
}

func TestRemoveManagedResources(t *testing.T) {
	config := &Config{Name: "proj"}
	r := &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		switch {
		case reflect.DeepEqual(args, []string{"network", "list", "--format", "json"}):
			return []byte(`[
				{"id":"proj_backend","configuration":{"name":"proj_backend","labels":{"com.dgodd.container-compose.project":"proj"}}},
				{"id":"default","configuration":{"name":"default","labels":{"com.apple.container.resource.role":"builtin"}}}
			]`), nil
		case reflect.DeepEqual(args, []string{"volume", "list", "--format", "json"}):
			return []byte(`[{"id":"proj_dbdata","configuration":{"name":"proj_dbdata","labels":{"com.dgodd.container-compose.project":"proj"}}}]`), nil
		}
		return nil, errors.New("unexpected output call")
	}}

	if err := config.RemoveNetworks(r); err != nil {
		t.Fatalf("RemoveNetworks: %v", err)
	}
	if err := config.RemoveVolumes(r); err != nil {
		t.Fatalf("RemoveVolumes: %v", err)
	}

	want := [][]string{
		{"network", "delete", "proj_backend"},
		{"volume", "delete", "proj_dbdata"},
	}
	if !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}
}
