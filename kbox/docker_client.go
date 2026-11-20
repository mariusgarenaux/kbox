package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"
)

// apiStartGrace gives the container process a moment to fail before kbox
// declares success. It matches the CLI transport so both report the same
// kinds of failures.
const (
	apiStartGrace = 300 * time.Millisecond
	apiLogTimeout = 10 * time.Second
)

// KBoxClient is the Docker-compatible API transport. Podman serves the same
// API on its service socket; the CLI transport in cli_client.go is used when
// no API endpoint is available.
type KBoxClient struct {
	cli     *client.Client
	ctx     context.Context
	runtime RuntimeInfo
	keep    bool
	staged  map[string]string // container ID -> staged connection-file dir
	mounts  []directoryMount
}

func newAPIClient(runtimeInfo RuntimeInfo) (*KBoxClient, error) {
	// Docker keeps its usual environment handling (TLS, DOCKER_API_VERSION);
	// the detected host is applied last. Podman only needs its version.
	opts := []client.Opt{client.WithAPIVersionNegotiation()}
	if runtimeInfo.Kind == RuntimeDocker {
		opts = append(opts, client.FromEnv)
	} else {
		opts = append(opts, client.WithVersionFromEnv())
	}
	opts = append(opts, client.WithHost(runtimeInfo.Host))

	cli, err := client.NewClientWithOpts(opts...)
	if err != nil {
		return nil, err
	}
	return &KBoxClient{
		cli:     cli,
		ctx:     context.Background(),
		runtime: runtimeInfo,
		keep:    keepContainerRequested(),
		staged:  make(map[string]string),
	}, nil
}

// Runtime reports the engine and transport selected for this client.
func (k *KBoxClient) Runtime() RuntimeInfo {
	return k.runtime
}

// DirectoryMounts reports the user directories exposed by the last start.
func (k *KBoxClient) DirectoryMounts() []directoryMount {
	return k.mounts
}

func (k *KBoxClient) ping(ctx context.Context) error {
	_, err := k.cli.Ping(ctx)
	return err
}

func (k *KBoxClient) StopContainer(containerID string) error {
	err := k.cli.ContainerStop(k.ctx, containerID, container.StopOptions{})

	if dir, ok := k.staged[containerID]; ok {
		os.RemoveAll(dir)
		delete(k.staged, containerID)
	}
	return err
}

func (k *KBoxClient) ConnectKBox(connectionFile string, dockerTag string, dockerRun []string) (string, error) {
	return k.ConnectKBoxWith(startRequest{
		ConnectionFile: connectionFile,
		Image:          dockerTag,
		Command:        dockerRun,
	})
}

func (k *KBoxClient) ConnectKBoxWith(req startRequest) (string, error) {
	spec, err := prepareKernelContainer(req, k.portBindHost(), containerOptions{
		StageConnectionFile: shouldStageConnectionFile(k.runtime.Kind),
	})
	if err != nil {
		return "", err
	}

	keep := k.keep
	if req.Keep != nil {
		keep = *req.Keep
	}

	resp, err := k.cli.ContainerCreate(k.ctx, &container.Config{
		Image:      spec.Image,
		Cmd:        spec.Command,
		Tty:        true,
		WorkingDir: spec.ContainerWorkingDir,
		Env:        spec.Env,
	}, &container.HostConfig{
		PortBindings: spec.Ports,
		AutoRemove:   !keep,
		Binds:        spec.bindMounts(),
	}, nil, nil, spec.Name)
	if err != nil {
		k.removeStaged(spec)
		return "", fmt.Errorf("error creating container: %w", err)
	}

	if err := k.cli.ContainerStart(k.ctx, resp.ID, container.StartOptions{}); err != nil {
		k.removeStaged(spec)
		return "", fmt.Errorf("error starting container: %w", err)
	}

	if err := k.verifyStarted(resp.ID); err != nil {
		k.removeStaged(spec)
		return "", err
	}
	if spec.StagedDir != "" {
		k.staged[resp.ID] = spec.StagedDir
	}
	k.mounts = spec.directoryMounts()
	return resp.ID, nil
}

func (k *KBoxClient) removeStaged(spec *kernelContainer) {
	if spec.StagedDir != "" {
		os.RemoveAll(spec.StagedDir)
	}
}

// verifyStarted catches a container that exits right after the start request
// returns. Without this, a missing kernel executable, an unreadable connection
// file or an incompatible image looks like a successful kernel start, and with
// AutoRemove the evidence disappears immediately.
func (k *KBoxClient) verifyStarted(id string) error {
	time.Sleep(apiStartGrace)

	info, err := k.cli.ContainerInspect(k.ctx, id)
	if err != nil {
		if !isMissingContainer(err) {
			// Do not fail a kernel start over an inspect problem unrelated to
			// the container's state.
			return nil
		}
		return k.startFailure(id, "", "")
	}

	if info.State != nil && info.State.Running {
		return nil
	}

	exitCode := ""
	if info.State != nil {
		exitCode = strconv.Itoa(info.State.ExitCode)
	}
	return k.startFailure(id, exitCode, k.logs(id))
}

func (k *KBoxClient) startFailure(id string, exitCode string, logs string) error {
	detail := ""
	if exitCode != "" {
		detail = " (exit code " + exitCode + ")"
	}

	engine := engineBinaryName(k.runtime.Kind)
	var hint string
	if k.keep {
		hint = fmt.Sprintf("inspect it with `%s logs %s`, then remove it with `%s rm -f %s`", engine, id, engine, id)
	} else {
		hint = fmt.Sprintf("the container may already be removed; retry with %s=1 to keep it, then run `%s logs %s`", envKeepContainer, engine, id)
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

func (k *KBoxClient) logs(id string) string {
	ctx, cancel := context.WithTimeout(k.ctx, apiLogTimeout)
	defer cancel()

	reader, err := k.cli.ContainerLogs(ctx, id, container.LogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Tail:       "20",
	})
	if err != nil {
		return ""
	}
	defer reader.Close()

	// Tty is set on the container, so the stream is not multiplexed.
	data, err := io.ReadAll(io.LimitReader(reader, 64*1024))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// kernelPortKeys lists the ZMQ ports declared in a Jupyter connection file.
// control_port is required for the frontend's control channel; without it the
// kernel starts but requests such as shutdown/interrupt cannot reach it.
var kernelPortKeys = []string{"shell_port", "iopub_port", "stdin_port", "hb_port", "control_port"}

// buildPortBindings publishes every kernel port on hostIP, keeping the same
// port number inside and outside the container. Missing optional ports are
// skipped; missing mandatory ports are reported instead of producing a kernel
// that silently cannot communicate.
func buildPortBindings(config map[string]interface{}, hostIP string) (nat.PortMap, error) {
	binds := make(nat.PortMap, len(kernelPortKeys))
	for _, key := range kernelPortKeys {
		raw, ok := config[key]
		if !ok || raw == nil {
			if key == "control_port" {
				// Older or hand-written connection files may omit it.
				continue
			}
			return nil, fmt.Errorf("connection file is missing %q", key)
		}

		port := fmt.Sprintf("%v", raw)
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, fmt.Errorf("invalid %q value %q in connection file", key, port)
		}

		binds[nat.Port(port+"/tcp")] = []nat.PortBinding{{
			HostIP:   hostIP,
			HostPort: port,
		}}
	}
	return binds, nil
}

// portBindHost selects the host interface used to publish kernel ports.
// Docker Desktop runs the daemon inside a VM and only forwards ports that are
// published on 0.0.0.0, so loopback-only bindings break macOS (and Docker
// Desktop on Linux). Native Linux daemons can use loopback, keeping kernels
// off the network. KBOX_PORT_BIND_HOST overrides the choice when needed.
func (k *KBoxClient) portBindHost() string {
	if host := os.Getenv("KBOX_PORT_BIND_HOST"); host != "" {
		return host
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		return "0.0.0.0"
	}
	if info, err := k.cli.Info(k.ctx); err == nil &&
		strings.Contains(info.OperatingSystem, "Docker Desktop") {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}
