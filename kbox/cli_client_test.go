package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/docker/go-connections/nat"
)

func TestBuildCLIRunArgs(t *testing.T) {
	spec := &kernelContainer{
		ConnectionFile:      "/tmp/kernel.json",
		Name:                "kernel-abc",
		Image:               "my-image:latest",
		Command:             []string{"python", "-m", "ipykernel_launcher", "-f", "/connection_file.json"},
		ContainerWorkingDir: "/workspace",
		Volumes:             []bindMount{{Host: "/data", Container: "/data", Options: "ro"}},
		Env:                 []string{"FOO=bar", "EMPTY="},
		Ports: nat.PortMap{
			"50001/tcp": {{HostIP: "127.0.0.1", HostPort: "50001"}},
			"50002/tcp": {{HostIP: "127.0.0.1", HostPort: "50002"}},
			"50003/tcp": {{HostIP: "127.0.0.1", HostPort: "50003"}},
			"50004/tcp": {{HostIP: "127.0.0.1", HostPort: "50004"}},
			"50005/tcp": {{HostIP: "127.0.0.1", HostPort: "50005"}},
		},
	}

	args := buildCLIRunArgs(spec, false)
	joined := strings.Join(args, " ")

	for _, want := range []string{
		"run -d --rm -t",
		"--name kernel-abc",
		"-w /workspace",
		"-v /tmp/kernel.json:/connection_file.json",
		"-v /data:/data:ro",
		"-e FOO=bar",
		"-e EMPTY=",
		"-p 127.0.0.1:50001:50001/tcp",
		"-p 127.0.0.1:50002:50002/tcp",
		"-p 127.0.0.1:50003:50003/tcp",
		"-p 127.0.0.1:50004:50004/tcp",
		"-p 127.0.0.1:50005:50005/tcp",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("arguments missing %q:\n%s", want, joined)
		}
	}

	imageIdx := indexOf(args, "my-image:latest")
	pythonIdx := indexOf(args, "python")
	if imageIdx == -1 || pythonIdx == -1 || imageIdx > pythonIdx {
		t.Fatalf("image must come before the container command: %v", args)
	}

	// Published ports must be options, not positional arguments.
	if strings.Contains(strings.Join(args[imageIdx:], " "), "-p") {
		t.Fatalf("port flags appear after the image: %v", args)
	}

	// The host working directory is never mounted implicitly.
	if strings.Contains(joined, "/home/me/project") {
		t.Fatalf("unexpected automatic project mount: %s", joined)
	}

	keepArgs := buildCLIRunArgs(spec, true)
	if strings.Contains(strings.Join(keepArgs, " "), "--rm") {
		t.Fatalf("keep mode must not pass --rm: %v", keepArgs)
	}
}

func TestFormatPortBinding(t *testing.T) {
	if got := formatPortBinding("50001/tcp", nat.PortBinding{HostIP: "0.0.0.0", HostPort: "50001"}); got != "0.0.0.0:50001:50001/tcp" {
		t.Fatalf("unexpected binding: %q", got)
	}
	if got := formatPortBinding("50001/tcp", nat.PortBinding{HostPort: "50001"}); got != "50001:50001/tcp" {
		t.Fatalf("unexpected binding: %q", got)
	}
}

func TestParseContainerID(t *testing.T) {
	cases := []struct {
		out  string
		want string
	}{
		{"abc123\n", "abc123"},
		{"warning line\nabc123\n", "abc123"},
		{"  abc123  ", "abc123"},
	}

	for _, tc := range cases {
		got, err := parseContainerID(tc.out)
		if err != nil {
			t.Fatalf("parseContainerID(%q) returned error: %v", tc.out, err)
		}
		if got != tc.want {
			t.Fatalf("parseContainerID(%q) = %q, want %q", tc.out, got, tc.want)
		}
	}

	if _, err := parseContainerID(" \n\t"); err == nil {
		t.Fatal("expected an error for empty output")
	}
}

// writeFakeCLI creates an executable that records its arguments and behaves
// enough like `run`/`inspect`/`logs`/`stop` for the client tests.
func writeFakeCLI(t *testing.T, dir string) string {
	t.Helper()

	path := filepath.Join(dir, "podman")
	script := `#!/bin/sh
printf '%s\n' "$@" >> "$KBOX_TEST_LOG"
case "$1" in
  run)
    echo fake-container-id
    ;;
  inspect)
    if [ -n "$KBOX_TEST_MISSING" ]; then
      echo "Error: no such object: fake-container-id" >&2
      exit 125
    fi
    if [ -n "$KBOX_TEST_NOT_RUNNING" ]; then
      echo "false 7"
    else
      echo "true 0"
    fi
    ;;
  logs)
    echo "kernel died: test failure"
    ;;
  stop)
    if [ -n "$KBOX_TEST_STOP_MISSING" ]; then
      echo "Error: no such container fake-container-id" >&2
      exit 125
    fi
    ;;
esac
exit 0
`
	if err := os.WriteFile(path, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCLIClientConnectAndStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	logFile := filepath.Join(dir, "args.log")
	t.Setenv("KBOX_TEST_LOG", logFile)
	t.Setenv("KBOX_PORT_BIND_HOST", "")

	connectionFile := filepath.Join(dir, "kernel.json")
	config := map[string]interface{}{
		"key":          "abc",
		"shell_port":   50001,
		"iopub_port":   50002,
		"stdin_port":   50003,
		"hb_port":      50004,
		"control_port": 50005,
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(connectionFile, data, 0644); err != nil {
		t.Fatal(err)
	}

	client := newCLIClient("podman", bin, RuntimeInfo{Kind: RuntimePodman, Transport: TransportCLI})
	id, err := client.ConnectKBox(connectionFile, "my-image:latest", []string{"python", "-m", "ipykernel_launcher", "-f", "/connection_file.json"})
	if err != nil {
		t.Fatalf("ConnectKBox returned error: %v", err)
	}
	if id != "fake-container-id" {
		t.Fatalf("unexpected container ID: %q", id)
	}

	if mounts := client.DirectoryMounts(); len(mounts) != 0 {
		t.Fatalf("no directory should be mounted implicitly: %+v", mounts)
	}

	updated, err := os.ReadFile(connectionFile)
	if err != nil {
		t.Fatal(err)
	}
	var updatedConfig map[string]interface{}
	if err := json.Unmarshal(updated, &updatedConfig); err != nil {
		t.Fatal(err)
	}
	if updatedConfig["ip"] != "0.0.0.0" {
		t.Fatalf("expected ip 0.0.0.0, got %v", updatedConfig["ip"])
	}

	if err := client.StopContainer(id); err != nil {
		t.Fatalf("StopContainer returned error: %v", err)
	}

	log, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	logged := string(log)
	for _, want := range []string{"run", "--name", "kernel-abc", "-p", "127.0.0.1:50001:50001/tcp", "stop", "--time", "1", "fake-container-id"} {
		if !strings.Contains(logged, want) {
			t.Fatalf("expected %q in CLI arguments:\n%s", want, logged)
		}
	}
}

func writeTestConnectionFile(t *testing.T, dir string) string {
	t.Helper()

	path := filepath.Join(dir, "kernel.json")
	config := map[string]interface{}{
		"key":          "abc",
		"shell_port":   50001,
		"iopub_port":   50002,
		"stdin_port":   50003,
		"hb_port":      50004,
		"control_port": 50005,
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCLIClientRejectsExitedContainer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	t.Setenv("KBOX_TEST_LOG", filepath.Join(dir, "args.log"))
	t.Setenv("KBOX_TEST_NOT_RUNNING", "1")
	t.Setenv("KBOX_PORT_BIND_HOST", "")

	client := newCLIClient("podman", bin, RuntimeInfo{Kind: RuntimePodman, Transport: TransportCLI})
	_, err := client.ConnectKBox(writeTestConnectionFile(t, dir), "my-image:latest", []string{"python", "-m", "ipykernel_launcher"})
	if err == nil {
		t.Fatal("expected an error for a container that exited")
	}
	for _, want := range []string{"exited immediately", "exit code 7", "kernel died: test failure", envKeepContainer} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should contain %q: %v", want, err)
		}
	}
}

func TestCLIClientRejectsRemovedContainer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	t.Setenv("KBOX_TEST_LOG", filepath.Join(dir, "args.log"))
	t.Setenv("KBOX_TEST_MISSING", "1")
	t.Setenv("KBOX_PORT_BIND_HOST", "")

	client := newCLIClient("podman", bin, RuntimeInfo{Kind: RuntimePodman, Transport: TransportCLI})
	_, err := client.ConnectKBox(writeTestConnectionFile(t, dir), "my-image:latest", []string{"python", "-m", "ipykernel_launcher"})
	if err == nil {
		t.Fatal("expected an error for a removed container")
	}
	for _, want := range []string{"exited immediately", envKeepContainer} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should contain %q: %v", want, err)
		}
	}
}

func TestCLIClientKeepContainer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	logFile := filepath.Join(dir, "args.log")
	t.Setenv("KBOX_TEST_LOG", logFile)
	t.Setenv(envKeepContainer, "1")
	t.Setenv("KBOX_PORT_BIND_HOST", "")

	client := newCLIClient("podman", bin, RuntimeInfo{Kind: RuntimePodman, Transport: TransportCLI})
	id, err := client.ConnectKBox(writeTestConnectionFile(t, dir), "my-image:latest", []string{"python", "-m", "ipykernel_launcher"})
	if err != nil {
		t.Fatalf("ConnectKBox returned error: %v", err)
	}
	if err := client.StopContainer(id); err != nil {
		t.Fatalf("StopContainer returned error: %v", err)
	}

	log, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	logged := string(log)
	if strings.Contains(logged, "--rm") {
		t.Fatalf("keep mode must not pass --rm:\n%s", logged)
	}
	if !strings.Contains(logged, "stop") {
		t.Fatalf("expected a stop call:\n%s", logged)
	}
}

func TestFindCLIOverride(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)

	t.Setenv("KBOX_PODMAN_BIN", bin)
	name, path, err := findCLI(RuntimePodman)
	if err != nil {
		t.Fatalf("findCLI returned error: %v", err)
	}
	if name != "podman" || path != bin {
		t.Fatalf("unexpected CLI: %q %q", name, path)
	}

	t.Setenv("KBOX_PODMAN_BIN", filepath.Join(dir, "missing"))
	if _, _, err := findCLI(RuntimePodman); err == nil {
		t.Fatal("expected an error for a missing override")
	}
}

func TestNewCLIClientForRequested(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	t.Setenv("KBOX_PODMAN_BIN", bin)
	t.Setenv("KBOX_DOCKER_BIN", filepath.Join(dir, "missing-docker"))

	t.Run("podman", func(t *testing.T) {
		client, err := newCLIClientForRequested(RuntimePodman)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		info := client.Runtime()
		if info.Kind != RuntimePodman || info.Transport != TransportCLI || info.Host != bin {
			t.Fatalf("unexpected runtime: %+v", info)
		}
	})

	t.Run("auto prefers podman", func(t *testing.T) {
		client, err := newCLIClientForRequested(RuntimeAuto)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if client.Runtime().Kind != RuntimePodman {
			t.Fatalf("expected podman, got %+v", client.Runtime())
		}
	})

	t.Run("docker reports a missing CLI", func(t *testing.T) {
		_, err := newCLIClientForRequested(RuntimeDocker)
		if err == nil || !strings.Contains(err.Error(), "KBOX_DOCKER_BIN") {
			t.Fatalf("expected a docker CLI error, got %v", err)
		}
	})
}

func TestNewKernelClientCLITransport(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script based test")
	}

	dir := t.TempDir()
	bin := writeFakeCLI(t, dir)
	t.Setenv(envTransport, string(TransportCLI))
	t.Setenv(envKBoxRuntime, string(RuntimePodman))
	t.Setenv("KBOX_PODMAN_BIN", bin)

	client, err := NewKernelClient()
	if err != nil {
		t.Fatalf("NewKernelClient returned error: %v", err)
	}
	if got := client.Runtime(); got.Transport != TransportCLI || got.Kind != RuntimePodman {
		t.Fatalf("unexpected runtime: %+v", got)
	}
}

func indexOf(values []string, want string) int {
	for i, value := range values {
		if value == want {
			return i
		}
	}
	return -1
}
