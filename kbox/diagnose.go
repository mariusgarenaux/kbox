package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const doctorTimeout = 10 * time.Second

// machineInspect is the subset of `podman machine inspect` used by doctor.
type machineInspect struct {
	ConfigDir struct {
		Path string
	}
	ConnectionInfo struct {
		PodmanSocket struct {
			Path string
		}
	}
	Name    string
	State   string
	Rootful bool
	Rosetta bool
}

// machineMount is one entry from the machine's on-disk configuration file.
type machineMount struct {
	Source string
	Target string
}

// doctorReport prints the runtime configuration and the checks that explain
// the usual macOS Podman failures: a stopped machine, an API socket the client
// cannot find, an image built for the wrong architecture, and host paths that
// the Podman machine does not share with its VM.
func doctorReport(args []string) {
	image := ""
	if len(args) > 0 {
		image = args[0]
	}

	fmt.Printf("kbox %s (%s/%s)\n", version, runtime.GOOS, runtime.GOARCH)
	fmt.Println("\nEnvironment:")
	for _, key := range []string{
		envKBoxRuntime, envTransport, envDockerHost, envContainerHost,
		"KBOX_PORT_BIND_HOST", envKeepContainer, "TMPDIR", "HOME",
	} {
		fmt.Printf("  %-22s %s\n", key, os.Getenv(key))
	}

	transport, transportErr := parseTransport()
	if transportErr != nil {
		fmt.Printf("\n[FAIL] transport: %v\n", transportErr)
	} else {
		fmt.Printf("\n[ok] transport: %s\n", transport)
	}

	info, runtimeErr := detectRuntime()
	if runtimeErr != nil {
		fmt.Printf("[FAIL] runtime: %v\n", runtimeErr)
		if _, err := requestedRuntimeKind(); err != nil {
			fmt.Printf("[FAIL] runtime selection: %v\n", err)
		}
		if isMacOS() {
			doctorPodman(image)
		}
		return
	}
	fmt.Printf("[ok] runtime: %s (host %s, source %s)\n", info.Kind, info.Host, info.Source)

	fmt.Println("\nAPI endpoint:")
	if err := validateEndpoint(info.Host); err != nil {
		fmt.Printf("  [FAIL] %v\n", err)
	} else if api, err := newAPIClient(info); err != nil {
		fmt.Printf("  [FAIL] cannot create API client: %v\n", err)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), apiProbeTimeout)
		err := api.ping(ctx)
		cancel()
		api.cli.Close()
		if err != nil {
			fmt.Printf("  [FAIL] cannot reach %s: %v\n", info.Host, err)
		} else {
			fmt.Printf("  [ok] %s answers\n", info.Host)
		}
	}

	requested, _ := requestedRuntimeKind()
	if info.Kind == RuntimePodman || requested == RuntimePodman {
		doctorPodman(image)
	}
}

func doctorPodman(image string) {
	fmt.Println("\nPodman:")
	_, path, err := findCLI(RuntimePodman)
	if err != nil {
		fmt.Printf("  [FAIL] %v\n", err)
		return
	}
	fmt.Printf("  [ok] CLI: %s\n", path)
	if out, err := runDoctorCommand(path, "--version"); err == nil {
		fmt.Printf("       %s\n", firstLine(out))
	} else {
		fmt.Printf("  [warn] `podman --version` failed: %v\n", err)
	}

	raw, err := runDoctorCommand(path, "machine", "inspect")
	if err != nil {
		fmt.Printf("  [FAIL] `podman machine inspect` failed: %v\n", err)
		hintMacPodman()
		return
	}

	var machines []machineInspect
	if err := json.Unmarshal([]byte(raw), &machines); err != nil {
		fmt.Printf("  [warn] cannot parse `podman machine inspect` output: %v\n", err)
		return
	}
	if len(machines) == 0 {
		fmt.Println("  [FAIL] no Podman machine exists")
		hintMacPodman()
		return
	}

	for _, m := range machines {
		fmt.Printf("  [ok] machine %q: state=%s rootful=%t rosetta=%t\n",
			m.Name, m.State, m.Rootful, m.Rosetta)
		if m.ConnectionInfo.PodmanSocket.Path != "" {
			fmt.Printf("       API socket: %s\n", m.ConnectionInfo.PodmanSocket.Path)
		}
		if !strings.EqualFold(m.State, "running") {
			fmt.Println("       [warn] machine is not running; run `podman machine start`")
		}
	}

	m := machines[0]
	if out, err := runDoctorCommand(path, "info", "--format",
		"{{.Host.Arch}} {{.Host.OS}} rootless={{.Host.Security.Rootless}}"); err == nil {
		fmt.Printf("  [ok] engine: %s\n", firstLine(out))
	} else {
		fmt.Printf("  [warn] `podman info` failed (machine stopped?): %v\n", err)
	}

	if strings.EqualFold(m.State, "running") {
		doctorImage(path, image, m)
	} else if image != "" {
		fmt.Println("  [info] image check skipped until the machine is running")
	}
	doctorMounts(path, m)
}

func doctorImage(path string, image string, m machineInspect) {
	if image == "" {
		return
	}

	out, err := runDoctorCommand(path, "image", "inspect", image,
		"--format", "{{.Os}}/{{.Architecture}}")
	if err != nil {
		fmt.Printf("  [info] image %s is not available locally (%v); it will be pulled\n", image, err)
		return
	}
	imagePlatform := firstLine(out)
	fmt.Printf("  [ok] image %s: %s\n", image, imagePlatform)

	hostArch, err := runDoctorCommand(path, "info", "--format", "{{.Host.Arch}}")
	if err != nil {
		return
	}
	hostArch = firstLine(hostArch)
	_, arch, _ := strings.Cut(imagePlatform, "/")
	if arch != "" && hostArch != "" && arch != hostArch && !m.Rosetta {
		fmt.Printf("  [FAIL] image is %s but the machine is %s and Rosetta is disabled; recreate the machine with Rosetta or use a %s image\n",
			imagePlatform, hostArch, hostArch)
	}
}

// doctorMounts reads the machine configuration file because `podman machine
// inspect` does not expose the configured volume mounts. It reports which host
// directories the VM can see and whether the current directory is one of them.
func doctorMounts(path string, m machineInspect) {
	roots := machineMountRoots(m)
	if len(roots) == 0 {
		fmt.Println("  [warn] could not determine machine mounts; assuming $HOME is shared")
		if home := os.Getenv("HOME"); home != "" {
			roots = []string{home}
		}
	}

	fmt.Println("  shared host directories:")
	for _, root := range roots {
		fmt.Printf("    %s\n", root)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return
	}
	if shared, root := sharedWith(cwd, roots); shared {
		fmt.Printf("  [ok] working directory is shared with the machine: %s (via %s)\n", cwd, root)
		return
	}
	fmt.Printf("  [FAIL] working directory is NOT shared with the machine: %s\n", cwd)
	fmt.Println("         Podman machine only mounts the directories listed above.")
	fmt.Println("         Either run kbox from a shared directory, or recreate the machine with:")
	fmt.Printf("           podman machine stop && podman machine rm && podman machine init --volume %s:%s\n", cwd, cwd)
}

func machineMountRoots(m machineInspect) []string {
	if m.ConfigDir.Path == "" || m.Name == "" {
		return nil
	}

	candidates := []string{filepath.Join(m.ConfigDir.Path, m.Name+".json")}
	if matches, err := filepath.Glob(filepath.Join(m.ConfigDir.Path, "*.json")); err == nil {
		candidates = append(candidates, matches...)
	}

	for _, candidate := range candidates {
		data, err := os.ReadFile(candidate)
		if err != nil {
			continue
		}
		var config struct {
			Mounts []machineMount
		}
		if err := json.Unmarshal(data, &config); err != nil {
			continue
		}
		var roots []string
		for _, mount := range config.Mounts {
			if mount.Source != "" {
				roots = append(roots, mount.Source)
			}
		}
		if len(roots) > 0 {
			return roots
		}
	}
	return nil
}

// sharedWith reports whether path is inside one of roots, resolving symlinks
// so /tmp and /private/tmp compare equal on macOS.
func sharedWith(path string, roots []string) (bool, string) {
	resolvedPath := resolvePath(path)
	for _, root := range roots {
		resolvedRoot := resolvePath(root)
		rel, err := filepath.Rel(resolvedRoot, resolvedPath)
		if err != nil {
			continue
		}
		if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
			return true, root
		}
	}
	return false, ""
}

func resolvePath(path string) string {
	clean := filepath.Clean(path)

	// Resolve the longest existing prefix; paths handed to kbox may not exist
	// yet (the working directory does, but individual mounts may not).
	current := clean
	var remainder []string
	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			for i := len(remainder) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, remainder[i])
			}
			return resolved
		}

		parent := filepath.Dir(current)
		if parent == current {
			return clean
		}
		remainder = append(remainder, filepath.Base(current))
		current = parent
	}
}

func runDoctorCommand(path string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), doctorTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = cliCommandEnv()
	out, err := cmd.CombinedOutput()
	trimmed := strings.TrimSpace(string(out))
	if err != nil {
		if trimmed != "" {
			return trimmed, fmt.Errorf("%w: %s", err, trimmed)
		}
		return trimmed, err
	}
	return trimmed, nil
}

func firstLine(value string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(value), "\n")
	return line
}

func hintMacPodman() {
	fmt.Println("         On macOS Podman runs in a VM: start it with `podman machine start`.")
}
