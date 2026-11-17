package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
)

// errHelpRequested is returned when the user asks for install help.
var errHelpRequested = errors.New("help requested")

// installOptions holds the parsed arguments of the install command.
type installOptions struct {
	Tag         string
	KernelInput string
	KernelName  string
	Runner      string
}

// parseInstallArgs parses `install [--runner <engine>] <image> <kernel> [name]`.
// Flags may appear anywhere, and --runner=value is accepted as well.
func parseInstallArgs(args []string) (installOptions, error) {
	var opts installOptions
	var positional []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--runner":
			if i+1 >= len(args) || strings.TrimSpace(args[i+1]) == "" {
				return opts, fmt.Errorf("--runner requires a value (docker, podman or auto)")
			}
			opts.Runner = strings.ToLower(strings.TrimSpace(args[i+1]))
			i++
		case strings.HasPrefix(arg, "--runner="):
			value := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(arg, "--runner=")))
			if value == "" {
				return opts, fmt.Errorf("--runner requires a value (docker, podman or auto)")
			}
			opts.Runner = value
		case arg == "-h" || arg == "--help":
			return opts, errHelpRequested
		case strings.HasPrefix(arg, "-"):
			return opts, fmt.Errorf("unknown option %q", arg)
		default:
			positional = append(positional, arg)
		}
	}

	if len(positional) < 2 {
		return opts, fmt.Errorf("install requires an image and a kernel name or kernelspec path")
	}
	if len(positional) > 3 {
		return opts, fmt.Errorf("too many arguments: %s", strings.Join(positional[3:], " "))
	}

	switch RuntimeKind(opts.Runner) {
	case "", RuntimeDocker, RuntimePodman, RuntimeAuto:
	default:
		return opts, fmt.Errorf("invalid --runner %q: expected docker, podman or auto", opts.Runner)
	}

	opts.Tag = positional[0]
	opts.KernelInput = positional[1]
	if len(positional) == 3 {
		opts.KernelName = positional[2]
	}
	return opts, nil
}

// kernelSpecEnv builds the env block of the generated kernel.json.
//
// Variables from the source kernelspec are kept for kbox itself, and the
// non-KBOX ones are also listed in KBOX_FORWARD_ENV so `kbox start` can pass
// exactly those into the container. KBOX_* variables are configuration for
// kbox and are deliberately not forwarded.
func kernelSpecEnv(source map[string]interface{}, runner string) map[string]string {
	env := map[string]string{}
	var forward []string

	if source != nil {
		if srcEnv, ok := source["env"].(map[string]interface{}); ok {
			for key, raw := range srcEnv {
				if key == "" {
					continue
				}
				env[key] = fmt.Sprintf("%v", raw)
				if !isKBoxEnv(key) {
					forward = append(forward, key)
				}
			}
		}
	}

	// A source kernelspec must not be able to define its own forwarding list.
	delete(env, envForward)

	if runner != "" {
		// Pin the engine for this kernel, so Jupyter does not depend on
		// the environment it was started from.
		env["KBOX_RUNTIME"] = runner
	}

	if len(forward) > 0 {
		sort.Strings(forward)
		listed, err := json.Marshal(forward)
		if err == nil {
			env[envForward] = string(listed)
		}
	}

	return env
}
