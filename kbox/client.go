package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

const (
	envTransport = "KBOX_TRANSPORT"

	// apiProbeTimeout is how long auto mode waits for an API endpoint to
	// answer before falling back to the Podman CLI.
	apiProbeTimeout = 3 * time.Second
)

// TransportKind selects how kbox reaches the container engine.
type TransportKind string

const (
	TransportAuto TransportKind = "auto"
	TransportAPI  TransportKind = "api"
	TransportCLI  TransportKind = "cli"
)

// KernelClient starts and stops kernel containers regardless of transport.
type KernelClient interface {
	Runtime() RuntimeInfo
	// ConnectKBox is the legacy entry point using only KBOX_* configuration.
	ConnectKBox(connectionFile string, image string, command []string) (string, error)
	// ConnectKBoxWith honours the flags parsed from `kbox run`.
	ConnectKBoxWith(req startRequest) (string, error)
	StopContainer(containerID string) error
	DirectoryMounts() []directoryMount
}

// clientOptions carries the host-side flags that override KBOX_* variables.
type clientOptions struct {
	Runtime   string
	Transport string
}

func parseTransport() (TransportKind, error) {
	return parseTransportWith(os.Getenv)
}

func parseTransportWith(getenv func(string) string) (TransportKind, error) {
	raw := strings.ToLower(strings.TrimSpace(getenv(envTransport)))
	if raw == "" {
		return TransportAuto, nil
	}
	switch transport := TransportKind(raw); transport {
	case TransportAuto, TransportAPI, TransportCLI:
		return transport, nil
	default:
		return "", fmt.Errorf("invalid %s=%q: expected auto, api or cli", envTransport, raw)
	}
}

// NewKernelClient selects an API or CLI transport for the configured engine.
//
//   - api:  Docker-compatible HTTP API (requires a runtime socket).
//   - cli:  the engine's CLI (podman/docker), which works without podman.socket.
//   - auto: prefer the API; for Podman, fall back to the podman CLI when no
//     API endpoint answers.
func NewKernelClient() (KernelClient, error) {
	return NewKernelClientWith(clientOptions{})
}

func NewKernelClientWith(opts clientOptions) (KernelClient, error) {
	getenv := envWithOverrides(opts)

	transport, err := parseTransportWith(getenv)
	if err != nil {
		return nil, err
	}

	requested, err := requestedRuntimeWith(getenv)
	if err != nil {
		return nil, err
	}

	if transport == TransportCLI {
		return newCLIClientForRequested(requested)
	}

	return selectKernelClient(transport, requested, func() (*KBoxClient, RuntimeInfo, error) {
		return connectAPIWith(getenv)
	}, newPodmanCLIClient)
}

// selectKernelClient is split out so the fallback rules can be tested without
// depending on the sockets available on the test machine.
func selectKernelClient(
	transport TransportKind,
	requested RuntimeKind,
	connect func() (*KBoxClient, RuntimeInfo, error),
	podmanCLI func() (*CLIClient, error),
) (KernelClient, error) {
	api, info, apiErr := connect()
	if apiErr == nil {
		return api, nil
	}

	if transport == TransportAPI {
		return nil, apiErr
	}

	// An explicitly configured endpoint is a user decision; do not silently
	// switch to a local CLI when it is unreachable.
	if info.Source == envDockerHost || info.Source == envContainerHost {
		return nil, apiErr
	}

	// Docker always needs its daemon, so the CLI cannot rescue a dead Docker
	// endpoint. Only fall back for Podman, whether pinned explicitly or chosen
	// by auto-detection; silently running on a different engine could use the
	// wrong image set.
	if requested == RuntimeDocker || info.Kind == RuntimeDocker {
		return nil, apiErr
	}

	cli, cliErr := podmanCLI()
	if cliErr == nil {
		return cli, nil
	}
	return nil, fmt.Errorf("%v; %v", apiErr, cliErr)
}

// connectAPI detects an endpoint, builds the Docker-compatible client and
// verifies that the service actually answers.
func connectAPI() (*KBoxClient, RuntimeInfo, error) {
	return connectAPIWith(os.Getenv)
}

func connectAPIWith(getenv func(string) string) (*KBoxClient, RuntimeInfo, error) {
	info, err := detectRuntimeWith(getenv, hostExists, runtime.GOOS, os.Getuid(), machineAPISocketCandidates()...)
	if err != nil {
		return nil, info, err
	}
	if err := validateEndpoint(info.Host); err != nil {
		return nil, info, err
	}
	info.Transport = TransportAPI

	api, err := newAPIClient(info)
	if err != nil {
		return nil, info, err
	}

	ctx, cancel := context.WithTimeout(context.Background(), apiProbeTimeout)
	defer cancel()
	if err := api.ping(ctx); err != nil {
		api.cli.Close()
		return nil, info, fmt.Errorf("cannot reach %s API endpoint %s: %w", info.Kind, info.Host, err)
	}
	return api, info, nil
}
