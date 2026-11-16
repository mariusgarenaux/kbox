package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// RuntimeKind identifies the container engine behind the Docker-compatible API.
type RuntimeKind string

const (
	RuntimeAuto   RuntimeKind = "auto"
	RuntimeDocker RuntimeKind = "docker"
	RuntimePodman RuntimeKind = "podman"
)

const (
	envKBoxRuntime    = "KBOX_RUNTIME"
	envDockerHost     = "DOCKER_HOST"
	envContainerHost  = "CONTAINER_HOST"
	envRuntimeDir     = "XDG_RUNTIME_DIR"
	dockerDefaultHost = "unix:///var/run/docker.sock"
)

// RuntimeInfo describes the selected engine, transport and why it was selected.
type RuntimeInfo struct {
	Kind      RuntimeKind
	Transport TransportKind
	Host      string
	Source    string
}

// requestedRuntimeWith validates KBOX_RUNTIME, defaulting to auto.
func requestedRuntimeWith(getenv func(string) string) (RuntimeKind, error) {
	requested := RuntimeKind(strings.ToLower(strings.TrimSpace(getenv(envKBoxRuntime))))
	if requested == "" {
		requested = RuntimeAuto
	}
	switch requested {
	case RuntimeAuto, RuntimeDocker, RuntimePodman:
		return requested, nil
	default:
		return "", fmt.Errorf("invalid %s=%q: expected docker, podman or auto", envKBoxRuntime, requested)
	}
}

func requestedRuntimeKind() (RuntimeKind, error) {
	return requestedRuntimeWith(os.Getenv)
}

// isMacOS is a seam for tests of platform-specific preparation.
func isMacOS() bool {
	return runtime.GOOS == "darwin"
}

// detectRuntime picks Docker or Podman from the environment and the sockets
// present on the machine. Docker is preferred when both are available so
// existing installations keep their current behaviour; KBOX_RUNTIME forces a
// specific engine.
func detectRuntime() (RuntimeInfo, error) {
	// os.Getuid works without a passwd entry, which matters for service
	// accounts that run Jupyter. It returns -1 on Windows, where the unix
	// socket candidates it guards are not used anyway.
	return detectRuntimeWith(os.Getenv, hostExists, runtime.GOOS, os.Getuid(), machineAPISocketCandidates()...)
}

// machineAPISocketCandidates asks the Podman CLI where its machine API
// sockets are. On macOS the path lives under $TMPDIR and changes each time the
// machine starts; Jupyter may not inherit TMPDIR at all (launchd, services),
// so probing a fixed path list is not reliable.
func machineAPISocketCandidates() []string {
	if runtime.GOOS != "darwin" {
		return nil
	}
	bin, err := exec.LookPath("podman")
	if err != nil {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	out, err := exec.CommandContext(ctx, bin, "machine", "inspect",
		"--format", "{{.ConnectionInfo.PodmanSocket.Path}}").Output()
	if err != nil {
		return nil
	}

	var hosts []string
	for _, line := range strings.Split(string(out), "\n") {
		path := strings.TrimSpace(line)
		if !filepath.IsAbs(path) {
			continue
		}
		hosts = append(hosts, "unix://"+path)
	}
	return uniqueHosts(hosts)
}

func detectRuntimeWith(getenv func(string) string, exists func(string) bool, goos string, uid int, extraPodmanHosts ...string) (RuntimeInfo, error) {
	requested, err := requestedRuntimeWith(getenv)
	if err != nil {
		return RuntimeInfo{}, err
	}

	dockerHost := strings.TrimSpace(getenv(envDockerHost))
	podmanHost := strings.TrimSpace(getenv(envContainerHost))
	dockerHosts := dockerCandidates(getenv, goos, uid)
	// Prefer the socket reported by the Podman CLI: on macOS it is the real
	// path for the current machine, while the fixed candidates may be stale
	// links left by an earlier machine.
	podmanHosts := uniqueHosts(append(append([]string{}, extraPodmanHosts...), podmanCandidates(getenv, goos, uid)...))

	switch requested {
	case RuntimePodman:
		if podmanHost != "" {
			return RuntimeInfo{Kind: RuntimePodman, Host: podmanHost, Source: envContainerHost}, nil
		}
		if dockerHost != "" && isPodmanHost(dockerHost) {
			return RuntimeInfo{Kind: RuntimePodman, Host: dockerHost, Source: envDockerHost}, nil
		}
		if host, ok := firstAvailable(podmanHosts, exists); ok {
			return RuntimeInfo{Kind: RuntimePodman, Host: host, Source: "auto-detected socket"}, nil
		}
		hint := fmt.Sprintf("start the Podman service or set %s", envContainerHost)
		if goos == "darwin" {
			hint = fmt.Sprintf(
				"start it with `podman machine start`, or set %s=unix://<path from `podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}`>",
				envContainerHost)
		}
		return RuntimeInfo{}, fmt.Errorf(
			"no Podman endpoint found (checked: %s); %s",
			strings.Join(podmanHosts, ", "), hint)

	case RuntimeDocker:
		if dockerHost != "" {
			return RuntimeInfo{Kind: RuntimeDocker, Host: dockerHost, Source: envDockerHost}, nil
		}
		if host, ok := firstAvailable(dockerHosts, exists); ok {
			return RuntimeInfo{Kind: RuntimeDocker, Host: host, Source: "auto-detected socket"}, nil
		}
		return RuntimeInfo{}, fmt.Errorf(
			"no Docker endpoint found (checked: %s); start Docker or set %s",
			strings.Join(dockerHosts, ", "), envDockerHost)
	}

	// auto
	if podmanHost != "" {
		return RuntimeInfo{Kind: RuntimePodman, Host: podmanHost, Source: envContainerHost}, nil
	}
	if dockerHost != "" {
		kind := RuntimeDocker
		if isPodmanHost(dockerHost) {
			kind = RuntimePodman
		}
		return RuntimeInfo{Kind: kind, Host: dockerHost, Source: envDockerHost}, nil
	}
	if host, ok := firstAvailable(dockerHosts, exists); ok {
		return RuntimeInfo{Kind: RuntimeDocker, Host: host, Source: "auto-detected socket"}, nil
	}
	if host, ok := firstAvailable(podmanHosts, exists); ok {
		return RuntimeInfo{Kind: RuntimePodman, Host: host, Source: "auto-detected socket"}, nil
	}

	checked := append(append([]string{}, dockerHosts...), podmanHosts...)
	return RuntimeInfo{}, fmt.Errorf(
		"no container runtime endpoint found (checked: %s); start Docker or Podman, or set %s (Docker) / %s (Podman)",
		strings.Join(checked, ", "), envDockerHost, envContainerHost)
}

func isPodmanHost(host string) bool {
	return strings.Contains(strings.ToLower(host), "podman")
}

// validateEndpoint rejects endpoint types the Docker-compatible client cannot
// dial. In particular, `podman system connection list` often reports an SSH
// URL, which needs a local socket or a port forward instead.
func validateEndpoint(host string) error {
	if strings.HasPrefix(strings.ToLower(host), "ssh://") {
		return fmt.Errorf("SSH endpoint %q is not supported; point DOCKER_HOST/CONTAINER_HOST at a local Docker-compatible socket (on macOS, enable Podman Desktop's Docker compatibility or forward podman.sock locally)", host)
	}
	return nil
}

// firstAvailable returns the first host that exists. Non-unix endpoints cannot
// be probed without connecting, so they are assumed to be available.
func firstAvailable(hosts []string, exists func(string) bool) (string, bool) {
	for _, host := range hosts {
		if exists(host) {
			return host, true
		}
	}
	return "", false
}

// hostExists reports whether a host endpoint is usable. Only unix sockets can
// be checked ahead of time; tcp/npipe endpoints are validated on first use.
func hostExists(host string) bool {
	if path, ok := strings.CutPrefix(host, "unix://"); ok {
		info, err := os.Stat(path)
		return err == nil && info.Mode()&os.ModeSocket != 0
	}
	return true
}

func dockerCandidates(getenv func(string) string, goos string, uid int) []string {
	var hosts []string
	if goos == "windows" {
		hosts = append(hosts, "npipe:////./pipe/docker_engine")
	}
	hosts = append(hosts, dockerDefaultHost)
	if xdg := getenv(envRuntimeDir); xdg != "" {
		hosts = append(hosts, "unix://"+filepath.Join(xdg, "docker.sock"))
	}
	if uid >= 0 {
		hosts = append(hosts, fmt.Sprintf("unix:///run/user/%d/docker.sock", uid))
	}

	// Docker Desktop and the common macOS alternatives keep their socket in
	// the user's home directory instead of /var/run. Docker Desktop on macOS
	// uses ~/.docker/run/docker.sock and only optionally symlinks it to
	// /var/run/docker.sock.
	if home := getenv("HOME"); home != "" {
		hosts = append(hosts,
			"unix://"+filepath.Join(home, ".docker", "run", "docker.sock"),     // Docker Desktop (macOS)
			"unix://"+filepath.Join(home, ".docker", "desktop", "docker.sock"), // Docker Desktop (Linux)
			"unix://"+filepath.Join(home, ".colima", "default", "docker.sock"), // Colima
			"unix://"+filepath.Join(home, ".colima", "docker", "docker.sock"),  // Colima (older layout)
			"unix://"+filepath.Join(home, ".orbstack", "run", "docker.sock"),   // OrbStack
			"unix://"+filepath.Join(home, ".rd", "docker.sock"),                // Rancher Desktop
		)
		for _, pattern := range []string{
			filepath.Join(home, ".colima", "*", "docker.sock"),
			filepath.Join(home, ".lima", "*", "sock", "docker.sock"),
		} {
			matches, err := filepath.Glob(pattern)
			if err != nil {
				continue
			}
			for _, match := range matches {
				hosts = append(hosts, "unix://"+match)
			}
		}
	}
	return uniqueHosts(hosts)
}

func podmanCandidates(getenv func(string) string, goos string, uid int) []string {
	var hosts []string
	if xdg := getenv(envRuntimeDir); xdg != "" {
		hosts = append(hosts, "unix://"+filepath.Join(xdg, "podman", "podman.sock"))
	}
	if uid >= 0 {
		hosts = append(hosts, fmt.Sprintf("unix:///run/user/%d/podman/podman.sock", uid))
	}
	if goos != "windows" {
		hosts = append(hosts, "unix:///run/podman/podman.sock")
	}

	// Podman Desktop exposes a local forwarded socket under the machine dir.
	// The exact sub-directory depends on the machine provider, so probe the
	// layouts used by current releases.
	if home := getenv("HOME"); home != "" {
		base := filepath.Join(home, ".local", "share", "containers", "podman", "machine")
		hosts = append(hosts, "unix://"+filepath.Join(base, "podman.sock"))
		for _, pattern := range []string{
			filepath.Join(base, "*", "podman.sock"),
			filepath.Join(base, "*", "*", "podman.sock"),
		} {
			matches, err := filepath.Glob(pattern)
			if err != nil {
				continue
			}
			for _, match := range matches {
				hosts = append(hosts, "unix://"+match)
			}
		}
	}

	// `podman machine` on macOS forwards the API to the per-user temp
	// directory (…/T/podman/<machine>-api.sock). The user-global symlink is
	// usually present too, but not every installation creates it, so probe the
	// real location as well.
	if tmp := getenv("TMPDIR"); tmp != "" {
		hosts = append(hosts, "unix://"+filepath.Join(tmp, "podman", "podman-machine-default-api.sock"))
		matches, err := filepath.Glob(filepath.Join(tmp, "podman", "*-api.sock"))
		if err == nil {
			for _, match := range matches {
				hosts = append(hosts, "unix://"+match)
			}
		}
	}
	return uniqueHosts(hosts)
}

// uniqueHosts removes duplicate endpoints so error messages and probing stay
// readable when the same socket is reachable through several candidate paths.
func uniqueHosts(hosts []string) []string {
	seen := make(map[string]struct{}, len(hosts))
	unique := hosts[:0]
	for _, host := range hosts {
		if _, ok := seen[host]; ok {
			continue
		}
		seen[host] = struct{}{}
		unique = append(unique, host)
	}
	return unique
}
