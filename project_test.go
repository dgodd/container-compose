package main

import (
	"reflect"
	"testing"
)

const sampleListJSON = `[
 {"id":"web-1","configuration":{"id":"proj-web","labels":{"com.dgodd.container-compose.project":"proj","com.dgodd.container-compose.service":"web"},"image":{"reference":"nginx:1"}},"status":{"state":"running"}},
 {"id":"old-1","configuration":{"id":"proj-old","labels":{"com.dgodd.container-compose.project":"proj","com.dgodd.container-compose.service":"old"},"image":{"reference":"busybox:1"}},"status":{"state":"exited"}},
 {"id":"other-1","configuration":{"id":"other-web","labels":{"com.dgodd.container-compose.project":"other","com.dgodd.container-compose.service":"web"},"image":{"reference":"nginx:1"}},"status":{"state":"running"}}
]`

func listRunner() *fakeRunner {
	return &fakeRunner{outputFn: func(args []string) ([]byte, error) {
		if !reflect.DeepEqual(args, []string{"list", "--all", "--format", "json"}) {
			return nil, nil
		}
		return []byte(sampleListJSON), nil
	}}
}

func TestProjectContainers(t *testing.T) {
	config := &Config{Name: "proj"}
	got, err := config.ProjectContainers(listRunner())
	if err != nil {
		t.Fatalf("ProjectContainers: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d containers, want 2: %+v", len(got), got)
	}
	// Sorted by name.
	if got[0].Name != "proj-old" || got[0].Service != "old" || got[0].State != "exited" || got[0].Image != "busybox:1" {
		t.Fatalf("unexpected first container: %+v", got[0])
	}
	if got[1].Name != "proj-web" || got[1].Service != "web" || got[1].State != "running" {
		t.Fatalf("unexpected second container: %+v", got[1])
	}
}

func TestOrphanContainers(t *testing.T) {
	config := &Config{Name: "proj", Services: map[string]*Service{
		"web": {Key: "web"},
	}}
	got, err := config.OrphanContainers(listRunner())
	if err != nil {
		t.Fatalf("OrphanContainers: %v", err)
	}
	if len(got) != 1 || got[0].Name != "proj-old" || got[0].Service != "old" {
		t.Fatalf("unexpected orphans: %+v", got)
	}
}

func TestContainerSummaryRemove(t *testing.T) {
	r := &fakeRunner{}
	running := ContainerSummary{Name: "proj-old", State: "running"}
	if err := running.Remove(r); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if want := [][]string{{"stop", "proj-old"}, {"delete", "proj-old"}}; !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}

	r = &fakeRunner{}
	stopped := ContainerSummary{Name: "proj-old", State: "exited"}
	if err := stopped.Remove(r); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if want := [][]string{{"delete", "proj-old"}}; !reflect.DeepEqual(r.runCalls, want) {
		t.Fatalf("got %v, want %v", r.runCalls, want)
	}
}
