package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/docker/go-connections/nat"
)

const (
	cliStopTimeout    = 30 * time.Second
	cliInspectTimeout = 10 * time.Second
	// cliStartGrace gives the container process a moment to fail before kbox
	// declares success. Missing executables, unreadable connection files and
	// SELinux denials usually fail well within this window.
	cliStartGrace    = 300 * time.Millisecond
	envKeepContainer = "KBOX_KEEP_CONTAINER"
)

// CLIClient talks to the engine by running its CLI. On Linux this avoids
// podman.socket entirely: Podman is daemonless and is designed to be driven
// this way.
type CLIClient struct {
	ctx     context.Context
	bin     string // "podman" or "docker"
	path    string // resolved executable
	runtime RuntimeInfo
	keep    bool
	staged  map[string]string // container ID -> staged connection-file dir
	mounts  []directoryMount
}

func newCLIClient(bin string, path string, info RuntimeInfo) *CLIClient {
	return &CLIClient{
		ctx:     context.Background(),
		bin:     bin,
		path:    path,
		runtime: info,
		keep:    keepContainerRequested(),
		staged:  make(map[string]string),
	}
}

// keepContainerRequested disables --rm so a container that immediately dies
// can still be inspected with the engine CLI.
func keepContainerRequested() bool {
	return keepContainerValue(os.Getenv(envKeepContainer))
}

func keepContainerValue(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

func (c *CLIClient) Runtime() RuntimeInfo {
	return c.runtime
}

// DirectoryMounts reports the user directories exposed by the last start.
func (c *CLIClient) DirectoryMounts() []directoryMount {
	return c.mounts
}

func engineBinaryName(kind RuntimeKind) string {
	if kind == RuntimeDocker {
		return "docker"
	}
	return "podman"
}

// findCLI resolves the engine CLI, honouring KBOX_PODMAN_BIN/KBOX_DOCKER_BIN
// so a systemd service with a minimal PATH can still use kbox.
func findCLI(kind RuntimeKind) (string, string, error) {
	name := engineBinaryName(kind)
	envKey := "KBOX_" + strings.ToUpper(name) + "_BIN"
	if override := strings.TrimSpace(os.Getenv(envKey)); override != "" {
		path, err := exec.LookPath(override)
		if err != nil {
			return "", "", fmt.Errorf("%s=%q is not executable: %w", envKey, override, err)
		}
		return name, path, nil
	}

	path, err := exec.LookPath(name)
	if err != nil {
		return "", "", fmt.Errorf("no %s CLI found in PATH (set %s to point at it)", name, envKey)
	}
	return name, path, nil
}

// newPodmanCLIClient is the auto-mode fallback when no Podman API answers.
func newPodmanCLIClient() (*CLIClient, error) {
	bin, path, err := findCLI(RuntimePodman)
	if err != nil {
		return nil, err
	}
	info := RuntimeInfo{
		Kind:      RuntimePodman,
		Transport: TransportCLI,
		Host:      path,
		Source:    "podman CLI",
	}
	return newCLIClient(bin, path, info), nil
}

// newCLIClientForRequested is used by KBOX_TRANSPORT=cli. Podman is preferred
// in auto mode because that is the engine that benefits from the CLI
// transport; set KBOX_RUNTIME=docker to force the docker CLI.
func newCLIClientForRequested(requested RuntimeKind) (KernelClient, error) {
	kinds := []RuntimeKind{RuntimePodman, RuntimeDocker}
	switch requested {
	case RuntimePodman:
		kinds = []RuntimeKind{RuntimePodman}
	case RuntimeDocker:
		kinds = []RuntimeKind{RuntimeDocker}
	}

	var problems []string
	for _, kind := range kinds {
		bin, path, err := findCLI(kind)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		info := RuntimeInfo{
			Kind:      kind,
			Transport: TransportCLI,
			Host:      path,
			Source:    string(kind) + " CLI",
		}
		return newCLIClient(bin, path, info), nil
	}
	return nil, fmt.Errorf("%s", strings.Join(problems, "; "))
}

func (c *CLIClient) ConnectKBox(connectionFile string, image string, command []string) (string, error) {
	return c.ConnectKBoxWith(startRequest{
		ConnectionFile: connectionFile,
		Image:          image,
		Command:        command,
	})
}

func (c *CLIClient) ConnectKBoxWith(req startRequest) (string, error) {
	spec, err := prepareKernelContainer(req, c.portBindHost(), containerOptions{
		StageConnectionFile: shouldStageConnectionFile(c.runtime.Kind),
	})
	if err != nil {
		return "", err
	}

	keep := c.keep
	if req.Keep != nil {
		keep = *req.Keep
	}
	cmd := exec.CommandContext(c.ctx, c.path, buildCLIRunArgs(spec, keep)...)
	cmd.Env = cliCommandEnv()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		c.removeStaged(spec)
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			if exitErr, ok := err.(*exec.ExitError); ok {
				detail = strings.TrimSpace(string(exitErr.Stderr))
			}
		}
		if detail != "" {
			return "", fmt.Errorf("error starting container with %s: %v: %s", c.bin, err, detail)
		}
		return "", fmt.Errorf("error starting container with %s: %w", c.bin, err)
	}

	id, err := parseContainerID(string(out))
	if err != nil {
		c.removeStaged(spec)
		return "", fmt.Errorf("error starting container with %s: %w", c.bin, err)
	}

	if err := c.verifyStarted(id); err != nil {
		c.removeStaged(spec)
		return "", err
	}
	if spec.StagedDir != "" {
		c.staged[id] = spec.StagedDir
	}
	c.mounts = spec.directoryMounts()
	return id, nil
}

func (c *CLIClient) removeStaged(spec *kernelContainer) {
	if spec.StagedDir != "" {
		os.RemoveAll(spec.StagedDir)
	}
}

// verifyStarted catches a container that exits right after `run -d` returns.
// A missing kernel executable, an unreadable connection file or an SELinux
// denial all look like a successful start otherwise, and with --rm the
// container (and its logs) disappears before anyone can look at it.
func (c *CLIClient) verifyStarted(id string) error {
	time.Sleep(cliStartGrace)

	out, err := c.output("inspect", "--format", "{{.State.Running}} {{.State.ExitCode}}", id)
	if err != nil {
		if !isMissingContainer(err) {
			// Do not fail a kernel start over an inspect problem unrelated to
			// the container's state.
			return nil
		}
		return c.startFailure(id, "", "")
	}

	fields := strings.Fields(out)
	if len(fields) > 0 && strings.EqualFold(fields[0], "true") {
		return nil
	}

	exitCode := ""
	if len(fields) > 1 {
		exitCode = fields[1]
	}
	return c.startFailure(id, exitCode, c.logs(id))
}

func (c *CLIClient) startFailure(id string, exitCode string, logs string) error {
	detail := ""
	if exitCode != "" {
		detail = " (exit code " + exitCode + ")"
	}

	var hint string
	if c.keep {
		hint = fmt.Sprintf("inspect it with `%s logs %s`, then remove it with `%s rm -f %s`", c.bin, id, c.bin, id)
	} else {
		hint = fmt.Sprintf("the container may already be gone because of --rm; retry with %s=1 to keep it, then run `%s logs %s`", envKeepContainer, c.bin, id)
	}

	extra := ""
	for _, failureHint := range containerFailureHints(logs) {
		extra += "\nhint: " + failureHint
	}

	if logs != "" {
		return fmt.Errorf("container %s exited immediately after start%s:\n%s\n%s%s", id, detail, logs, hint, extra)
	}
	return fmt.Errorf("container %s exited immediately after start%s\n%s%s", id, detail, hint, extra)
}

func (c *CLIClient) logs(id string) string {
	out, err := c.output("logs", "--tail", "20", id)
	if err != nil {
		return ""
	}
	return out
}

func (c *CLIClient) output(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(c.ctx, cliInspectTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.path, args...)
	cmd.Env = cliCommandEnv()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return strings.TrimSpace(string(out)), nil
	}

	detail := strings.TrimSpace(stderr.String())
	if detail == "" {
		if exitErr, ok := err.(*exec.ExitError); ok {
			detail = strings.TrimSpace(string(exitErr.Stderr))
		}
	}
	if detail != "" {
		return strings.TrimSpace(string(out)), fmt.Errorf("%w: %s", err, detail)
	}
	return strings.TrimSpace(string(out)), err
}

func (c *CLIClient) StopContainer(containerID string) error {
	// keep mode intentionally leaves the stopped container behind so its logs
	// and exit code can be inspected; remove it with `podman rm -f <id>`.
	err := c.stop(containerID)

	if dir, ok := c.staged[containerID]; ok {
		os.RemoveAll(dir)
		delete(c.staged, containerID)
	}
	return err
}

func (c *CLIClient) stop(containerID string) error {
	ctx, cancel := context.WithTimeout(c.ctx, cliStopTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, c.path, "stop", "--time", "1", containerID)
	cmd.Env = cliCommandEnv()

	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return nil
	}

	detail := strings.TrimSpace(stderr.String())
	if detail == "" {
		detail = strings.TrimSpace(string(out))
	}
	lower := strings.ToLower(detail)
	for _, benign := range []string{"no such container", "not found", "not running", "already stopped"} {
		if strings.Contains(lower, benign) {
			return nil
		}
	}
	if detail != "" {
		return fmt.Errorf("error stopping container %s: %v: %s", containerID, err, detail)
	}
	return fmt.Errorf("error stopping container %s: %w", containerID, err)
}

// portBindHost mirrors the API transport: Docker/Podman machines forward
// published ports from a VM, while a native Linux engine can stay on loopback.
func (c *CLIClient) portBindHost() string {
	if host := os.Getenv("KBOX_PORT_BIND_HOST"); host != "" {
		return host
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

// buildCLIRunArgs keeps the container semantics used by the API transport:
// detached, auto-removed, TTY, same bind mounts and published ZMQ ports.
// keep drops --rm so a failed container survives long enough to be inspected.
func buildCLIRunArgs(spec *kernelContainer, keep bool) []string {
	args := []string{"run", "-d"}
	if !keep {
		args = append(args, "--rm")
	}
	args = append(args,
		"-t",
		"--name", spec.Name,
		"-w", spec.ContainerWorkingDir,
	)
	for _, mount := range spec.bindMounts() {
		args = append(args, "-v", mount)
	}
	for _, entry := range spec.Env {
		args = append(args, "-e", entry)
	}
	for _, port := range sortedPorts(spec.Ports) {
		for _, binding := range spec.Ports[port] {
			args = append(args, "-p", formatPortBinding(port, binding))
		}
	}
	args = append(args, spec.Image)
	return append(args, spec.Command...)
}

func formatPortBinding(port nat.Port, binding nat.PortBinding) string {
	if binding.HostIP != "" {
		return fmt.Sprintf("%s:%s:%s", binding.HostIP, binding.HostPort, port)
	}
	return fmt.Sprintf("%s:%s", binding.HostPort, port)
}

func sortedPorts(ports nat.PortMap) []nat.Port {
	keys := make([]nat.Port, 0, len(ports))
	for port := range ports {
		keys = append(keys, port)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	return keys
}

// parseContainerID accepts the single line emitted by `run -d`, ignoring any
// stray warnings that may end up on stdout.
func parseContainerID(out string) (string, error) {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("container runtime did not return a container ID")
}

// cliCommandEnv restores XDG_RUNTIME_DIR for rootless Podman when kbox is
// launched from a service with a minimal environment but the user runtime
// directory exists.
func cliCommandEnv() []string {
	env := os.Environ()
	if runtime.GOOS != "linux" || os.Getenv(envRuntimeDir) != "" {
		return env
	}

	uid := os.Getuid()
	if uid <= 0 {
		return env
	}
	dir := fmt.Sprintf("/run/user/%d", uid)
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return env
	}

	// Replace an empty assignment instead of appending a duplicate: getenv in
	// the child would otherwise keep returning the empty value.
	prefix := envRuntimeDir + "="
	filtered := env[:0]
	for _, entry := range env {
		if !strings.HasPrefix(entry, prefix) {
			filtered = append(filtered, entry)
		}
	}
	return append(filtered, prefix+dir)
}
