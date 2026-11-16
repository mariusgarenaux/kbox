package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func fakeEnv(vars map[string]string) func(string) string {
	return func(key string) string {
		return vars[key]
	}
}

func fakeExists(paths ...string) func(string) bool {
	available := make(map[string]bool, len(paths))
	for _, path := range paths {
		available[path] = true
	}
	return func(host string) bool {
		if path, ok := strings.CutPrefix(host, "unix://"); ok {
			return available[path]
		}
		return true
	}
}

func TestDetectRuntimeAuto(t *testing.T) {
	baseEnv := map[string]string{
		"XDG_RUNTIME_DIR": "/tmp/xdg",
		"HOME":            "/nonexistent-home",
	}

	t.Run("CONTAINER_HOST selects podman", func(t *testing.T) {
		env := map[string]string{"CONTAINER_HOST": "unix:///run/podman/podman.sock"}

		info, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimePodman || info.Host != "unix:///run/podman/podman.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("DOCKER_HOST selects docker", func(t *testing.T) {
		env := map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}

		info, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimeDocker || info.Host != "unix:///var/run/docker.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("DOCKER_HOST pointing at podman is detected as podman", func(t *testing.T) {
		env := map[string]string{
			"DOCKER_HOST": "unix:///home/me/.local/share/containers/podman/machine/applehv/podman.sock",
		}

		info, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimePodman {
			t.Fatalf("expected podman, got %+v", info)
		}
	})

	t.Run("prefers docker when both sockets exist", func(t *testing.T) {
		exists := fakeExists("/var/run/docker.sock", "/tmp/xdg/podman/podman.sock")

		info, err := detectRuntimeWith(fakeEnv(baseEnv), exists, "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimeDocker || info.Host != "unix:///var/run/docker.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("falls back to podman socket", func(t *testing.T) {
		exists := fakeExists("/tmp/xdg/podman/podman.sock")

		info, err := detectRuntimeWith(fakeEnv(baseEnv), exists, "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimePodman || info.Host != "unix:///tmp/xdg/podman/podman.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("reports when nothing is available", func(t *testing.T) {
		_, err := detectRuntimeWith(fakeEnv(baseEnv), fakeExists(), "linux", 1000)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "no container runtime endpoint found") {
			t.Fatalf("unexpected error: %v", err)
		}
		for _, want := range []string{"DOCKER_HOST", "CONTAINER_HOST"} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error should mention %s: %v", want, err)
			}
		}
	})
}

func TestDetectRuntimeForced(t *testing.T) {
	t.Run("podman ignores a docker DOCKER_HOST", func(t *testing.T) {
		env := map[string]string{
			"KBOX_RUNTIME":    "podman",
			"DOCKER_HOST":     "unix:///var/run/docker.sock",
			"XDG_RUNTIME_DIR": "/tmp/xdg",
			"HOME":            "/nonexistent-home",
		}
		exists := fakeExists("/var/run/docker.sock", "/tmp/xdg/podman/podman.sock")

		info, err := detectRuntimeWith(fakeEnv(env), exists, "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimePodman || info.Host != "unix:///tmp/xdg/podman/podman.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("podman accepts a podman DOCKER_HOST", func(t *testing.T) {
		env := map[string]string{
			"KBOX_RUNTIME": "podman",
			"DOCKER_HOST":  "unix:///run/user/1000/podman/podman.sock",
		}

		info, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimePodman || info.Source != "DOCKER_HOST" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("podman reports a missing endpoint", func(t *testing.T) {
		env := map[string]string{"KBOX_RUNTIME": "podman", "HOME": "/nonexistent-home"}

		_, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err == nil || !strings.Contains(err.Error(), "no Podman endpoint found") {
			t.Fatalf("unexpected error: %v", err)
		}
	})

	t.Run("docker ignores CONTAINER_HOST", func(t *testing.T) {
		env := map[string]string{
			"KBOX_RUNTIME":    "docker",
			"CONTAINER_HOST":  "unix:///run/podman/podman.sock",
			"XDG_RUNTIME_DIR": "/tmp/xdg",
			"HOME":            "/nonexistent-home",
		}
		exists := fakeExists("/tmp/xdg/docker.sock")

		info, err := detectRuntimeWith(fakeEnv(env), exists, "linux", 1000)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if info.Kind != RuntimeDocker || info.Host != "unix:///tmp/xdg/docker.sock" {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("rejects an unknown runtime", func(t *testing.T) {
		env := map[string]string{"KBOX_RUNTIME": "containerd"}

		_, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "linux", 1000)
		if err == nil || !strings.Contains(err.Error(), "invalid KBOX_RUNTIME") {
			t.Fatalf("unexpected error: %v", err)
		}
	})
}

func TestDetectRuntimeMacHomeSockets(t *testing.T) {
	const home = "/Users/me"

	cases := []struct {
		name string
		path string
	}{
		{"docker desktop", filepath.Join(home, ".docker", "run", "docker.sock")},
		{"colima", filepath.Join(home, ".colima", "default", "docker.sock")},
		{"orbstack", filepath.Join(home, ".orbstack", "run", "docker.sock")},
		{"rancher desktop", filepath.Join(home, ".rd", "docker.sock")},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"KBOX_RUNTIME": "docker",
				"HOME":         home,
			}

			info, err := detectRuntimeWith(fakeEnv(env), fakeExists(tc.path), "darwin", 501)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			want := "unix://" + tc.path
			if info.Kind != RuntimeDocker || info.Host != want {
				t.Fatalf("expected %s, got %+v", want, info)
			}
		})
	}

	t.Run("error lists the home sockets", func(t *testing.T) {
		env := map[string]string{"HOME": home}

		_, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "darwin", 501)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), filepath.Join(home, ".docker", "run", "docker.sock")) {
			t.Fatalf("error should list the Docker Desktop socket: %v", err)
		}
	})
}

func TestDetectRuntimePodmanMachineSocket(t *testing.T) {
	const home = "/Users/me"
	const tmpdir = "/var/folders/ab/T"

	t.Run("TMPDIR machine socket", func(t *testing.T) {
		env := map[string]string{
			"KBOX_RUNTIME": "podman",
			"HOME":         home,
			"TMPDIR":       tmpdir,
		}
		socket := filepath.Join(tmpdir, "podman", "podman-machine-default-api.sock")

		info, err := detectRuntimeWith(fakeEnv(env), fakeExists(socket), "darwin", 501)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "unix://" + socket
		if info.Kind != RuntimePodman || info.Host != want {
			t.Fatalf("expected %s, got %+v", want, info)
		}
	})

	t.Run("named machine socket", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("unix sockets are not available on Windows")
		}

		tmp := t.TempDir()
		dir := filepath.Join(tmp, "podman")
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		socket := filepath.Join(dir, "custom-machine-api.sock")
		listener, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()

		env := map[string]string{
			"KBOX_RUNTIME": "podman",
			"HOME":         "/nonexistent-home",
			"TMPDIR":       tmp,
		}
		exists := func(host string) bool {
			return host == "unix://"+socket
		}

		info, err := detectRuntimeWith(fakeEnv(env), exists, runtime.GOOS, -1)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		want := "unix://" + socket
		if info.Kind != RuntimePodman || info.Host != want {
			t.Fatalf("expected %s, got %+v", want, info)
		}
	})
}

func TestDetectRuntimeExtraPodmanHost(t *testing.T) {
	socket := "/var/folders/ab/T/podman/podman-machine-default-api.sock"
	env := map[string]string{
		"KBOX_RUNTIME": "podman",
		"HOME":         "/nonexistent-home",
	}

	info, err := detectRuntimeWith(fakeEnv(env), fakeExists(socket), "darwin", 501, "unix://"+socket)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := "unix://" + socket
	if info.Kind != RuntimePodman || info.Host != want {
		t.Fatalf("expected %s, got %+v", want, info)
	}

	t.Run("missing extra host is ignored", func(t *testing.T) {
		_, err := detectRuntimeWith(fakeEnv(env), fakeExists(), "darwin", 501, "unix://"+socket)
		if err == nil {
			t.Fatal("expected an error")
		}
		if !strings.Contains(err.Error(), "podman machine start") {
			t.Fatalf("error should mention podman machine: %v", err)
		}
	})
}

func TestValidateEndpoint(t *testing.T) {
	for _, host := range []string{
		"unix:///run/podman/podman.sock",
		"tcp://127.0.0.1:2375",
	} {
		if err := validateEndpoint(host); err != nil {
			t.Fatalf("validateEndpoint(%q) returned error: %v", host, err)
		}
	}

	err := validateEndpoint("ssh://core@127.0.0.1:50022/run/user/501/podman/podman.sock")
	if err == nil {
		t.Fatal("expected an error for an SSH endpoint")
	}
	if !strings.Contains(err.Error(), "not supported") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestHostExistsRequiresSocket(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not available on Windows")
	}

	dir := t.TempDir()

	regular := filepath.Join(dir, "regular.sock")
	if err := os.WriteFile(regular, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if hostExists("unix://" + regular) {
		t.Fatal("a regular file should not be treated as a runtime socket")
	}

	socket := filepath.Join(dir, "real.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	if !hostExists("unix://" + socket) {
		t.Fatal("a unix socket should be detected")
	}
}
