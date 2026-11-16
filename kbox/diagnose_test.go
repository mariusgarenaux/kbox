package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestSharedWith(t *testing.T) {
	cases := []struct {
		path  string
		roots []string
		want  bool
	}{
		{"/home/me/project", []string{"/home/me"}, true},
		{"/home/me", []string{"/home/me"}, true},
		{"/home/me2/project", []string{"/home/me"}, false},
		{"/Volumes/data/project", []string{"/Users/me", "/Volumes/data"}, true},
	}

	for _, tc := range cases {
		got, _ := sharedWith(tc.path, tc.roots)
		if got != tc.want {
			t.Fatalf("sharedWith(%q, %v) = %t, want %t", tc.path, tc.roots, got, tc.want)
		}
	}
}

func TestSharedWithResolvesSymlinks(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real")
	if err := os.MkdirAll(real, 0755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}

	got, _ := sharedWith(filepath.Join(link, "project"), []string{real})
	if !got {
		t.Fatalf("expected %q to be under %q after resolving symlinks", link, real)
	}
}

func TestMachineMountRoots(t *testing.T) {
	configDir := t.TempDir()
	name := "podman-machine-default"

	config := map[string]interface{}{
		"Name": name,
		"Mounts": []map[string]string{
			{"Source": "/Users/me", "Target": "/Users/me"},
			{"Source": "/Volumes/data", "Target": "/Volumes/data"},
		},
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, name+".json"), data, 0644); err != nil {
		t.Fatal(err)
	}

	m := machineInspect{Name: name}
	m.ConfigDir.Path = configDir

	roots := machineMountRoots(m)
	if len(roots) != 2 || roots[0] != "/Users/me" || roots[1] != "/Volumes/data" {
		t.Fatalf("unexpected mounts: %v", roots)
	}
}

func TestFirstLine(t *testing.T) {
	if got := firstLine("\n  first\nsecond\n"); got != "first" {
		t.Fatalf("firstLine returned %q", got)
	}
}
