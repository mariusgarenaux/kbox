package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/docker/go-connections/nat"
)

// envForward lists the variables taken from the original kernel.json that must
// be passed into the container. It is written by `kbox install` so `kbox start`
// does not have to guess which host variables the user wanted.
const envForward = "KBOX_FORWARD_ENV"

// kernelContainer is the engine-neutral description of a kernel container.
// Both the API and CLI transports build from this.
type kernelContainer struct {
	ConnectionFile string
	Name           string
	Image          string
	Command        []string
	WorkingDir     string
	Ports          nat.PortMap
	Env            []string // KEY=VALUE pairs forwarded into the container

	// StagedDir is set when the connection file was copied into a directory
	// that the container engine can see. It is removed when the container
	// stops.
	StagedDir string
}

// containerOptions controls engine-specific preparation.
type containerOptions struct {
	// StageConnectionFile copies the rewritten connection file into the user
	// cache directory instead of modifying the original in place.
	//
	// Podman machine on macOS only shares a few host directories with its VM
	// ($HOME by default). Jupyter may keep its runtime directory elsewhere
	// (for example /var/folders or /tmp), where the mount silently points at
	// the VM's own empty directory and the kernel cannot read its connection
	// file. The cache directory lives under $HOME, which is always shared.
	StageConnectionFile bool
}

// prepareKernelContainer rewrites the connection file for container access and
// resolves the container name, mounts and published ports.
func prepareKernelContainer(connectionFile string, image string, command []string, hostIP string, opts containerOptions) (*kernelContainer, error) {
	// Ensure connectionFile is an absolute path.
	absConnFile, err := filepath.Abs(connectionFile)
	if err != nil {
		return nil, fmt.Errorf("error resolving absolute path for connection file: %w", err)
	}

	env, err := forwardedContainerEnv(os.Getenv, os.LookupEnv)
	if err != nil {
		return nil, err
	}

	data, err := os.ReadFile(absConnFile)
	if err != nil {
		return nil, fmt.Errorf("error reading connection file: %w", err)
	}

	var config map[string]interface{}
	if err := json.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("error parsing JSON: %w", err)
	}

	// The kernel must bind all interfaces inside the container so the
	// published host ports can reach it (required on macOS/Windows).
	config["ip"] = "0.0.0.0"
	modifiedData, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("error marshaling JSON: %w", err)
	}

	mountedFile := absConnFile
	var stagedDir string
	if opts.StageConnectionFile {
		mountedFile, stagedDir, err = stageConnectionFile(modifiedData)
		if err != nil {
			return nil, err
		}
	} else if err := writeContainerConnectionFile(absConnFile, modifiedData); err != nil {
		// Update in place when possible: the container mount points directly
		// at the file Jupyter created.
		return nil, fmt.Errorf("error writing connection file: %w", err)
	}

	key := fmt.Sprintf("%v", config["key"])
	if key == "<nil>" {
		key = "kbox-kernel"
	}

	ports, err := buildPortBindings(config, hostIP)
	if err != nil {
		if stagedDir != "" {
			os.RemoveAll(stagedDir)
		}
		return nil, err
	}

	cwd, _ := os.Getwd()
	if opts.StageConnectionFile {
		// /tmp and /var are symlinks to /private on macOS. Podman machine
		// shares the resolved path, so mount that one.
		if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
			cwd = resolved
		}
	}

	return &kernelContainer{
		ConnectionFile: mountedFile,
		Name:           "kernel-" + key,
		Image:          image,
		Command:        command,
		WorkingDir:     cwd,
		Ports:          ports,
		Env:            env,
		StagedDir:      stagedDir,
	}, nil
}

// isKBoxEnv reports whether a variable configures kbox itself. Those variables
// must stay on the host: forwarding them could change the engine or transport
// seen by the kernel process inside the container.
func isKBoxEnv(key string) bool {
	return strings.HasPrefix(key, "KBOX_")
}

// forwardedContainerEnv turns KBOX_FORWARD_ENV, the list written by
// `kbox install`, into KEY=VALUE pairs for the container. Only variables
// explicitly listed there are forwarded, so the ambient environment of the
// Jupyter process does not leak into the image. Missing variables are skipped.
func forwardedContainerEnv(getenv func(string) string, lookupEnv func(string) (string, bool)) ([]string, error) {
	raw := strings.TrimSpace(getenv(envForward))
	if raw == "" {
		return nil, nil
	}

	var keys []string
	if err := json.Unmarshal([]byte(raw), &keys); err != nil {
		return nil, fmt.Errorf("invalid %s (expected a JSON array of environment variable names): %w", envForward, err)
	}

	env := make([]string, 0, len(keys))
	for _, key := range keys {
		if key == "" || strings.ContainsAny(key, "=\x00") || isKBoxEnv(key) {
			continue
		}
		value, ok := lookupEnv(key)
		if !ok {
			continue
		}
		env = append(env, key+"="+value)
	}
	sort.Strings(env)
	return env, nil
}

// writeContainerConnectionFile writes the container-ready connection file and widens
// its mode so a container process running as another UID can read it.
//
// os.WriteFile keeps the mode of an existing file and applies the umask to a
// new one. Jupyter usually creates the connection file as 0600, and a strict
// umask can leave even a new 0644 file unreadable by the image's user, which
// produces a PermissionError on /connection_file.json. chmod after writing
// makes the result independent of both.
func writeContainerConnectionFile(path string, data []byte) error {
	if err := os.WriteFile(path, data, 0644); err != nil {
		return err
	}
	return os.Chmod(path, 0644)
}

// stageConnectionFile writes the container-ready connection file under the
// user cache directory, which Podman machine shares with its VM on macOS.
func stageConnectionFile(data []byte) (file string, dir string, err error) {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		if home := os.Getenv("HOME"); home != "" {
			base = filepath.Join(home, ".cache")
		} else {
			return "", "", fmt.Errorf("cannot find a shared directory for the connection file: %w", err)
		}
	}

	root := filepath.Join(base, "kbox")
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", "", fmt.Errorf("error creating %s: %w", root, err)
	}

	dir, err = os.MkdirTemp(root, "kernel-")
	if err != nil {
		return "", "", fmt.Errorf("error creating a staging directory: %w", err)
	}

	file = filepath.Join(dir, "connection.json")
	if err := writeContainerConnectionFile(file, data); err != nil {
		os.RemoveAll(dir)
		return "", "", fmt.Errorf("error staging connection file: %w", err)
	}
	return file, dir, nil
}

// shouldStageConnectionFile reports whether the connection file should be
// copied into a location the engine's VM shares. Only Podman on macOS needs
// this: Docker Desktop and native Linux engines can see the original path.
func shouldStageConnectionFile(kind RuntimeKind) bool {
	return kind == RuntimePodman && isMacOS()
}

// containerFailureHints turns the most common container log lines into a
// concrete next step. Both transports share these hints.
func containerFailureHints(logs string) []string {
	lower := strings.ToLower(logs)
	var hints []string
	if strings.Contains(lower, "exec format error") {
		hints = append(hints, "the image was built for a different CPU architecture; enable Rosetta for the Podman machine or use an image matching the host (see `kbox doctor`)")
	}
	if strings.Contains(lower, "permission denied") {
		hints = append(hints, "the container cannot read a mounted file; check the engine's shared directories with `kbox doctor`")
	}
	return hints
}

// isMissingContainer matches the varied wording Docker and Podman use when a
// container is already gone or was auto-removed.
func isMissingContainer(err error) bool {
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"no such container", "no such object", "does not exist", "not found"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}
