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

// installOptions holds the parsed arguments of the install command. The
// container-facing options are baked into the generated kernelspec argv.
type installOptions struct {
	Tag         string
	KernelInput string
	KernelName  string
	Runner      string
	Transport   string
	Volumes     []bindMount
	Env         []string
	Workdir     string
	Name        string
	Keep        *bool
}

// parseInstallArgs parses `install [OPTIONS] <image> <kernel> [name]`. Flags
// may appear anywhere and accept both "--flag value" and "--flag=value".
func parseInstallArgs(args []string) (installOptions, error) {
	var opts installOptions
	var positional []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		name, inline, hasInline := splitLongFlag(arg)
		switch name {
		case "--runner", flagRuntime:
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			value = strings.ToLower(strings.TrimSpace(value))
			if value == "" {
				return opts, fmt.Errorf("--runner requires a value (docker, podman or auto)")
			}
			opts.Runner = value
		case flagTransport:
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			normalized, err := normalizeTransportValue(value)
			if err != nil {
				return opts, err
			}
			opts.Transport = normalized
		case "-v", "--volume":
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			mount, err := parseVolumeMount(value)
			if err != nil {
				return opts, err
			}
			opts.Volumes = append(opts.Volumes, mount)
		case "-e", "--env":
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			if err := validateEnvEntries([]string{value}); err != nil {
				return opts, err
			}
			opts.Env = append(opts.Env, value)
		case "-w", "--workdir":
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			if strings.TrimSpace(value) == "" {
				return opts, fmt.Errorf("%s requires a non-empty value", name)
			}
			opts.Workdir = value
		case "--name":
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			if err := validateContainerName(value); err != nil {
				return opts, err
			}
			opts.Name = value
		case "--rm", "--no-rm":
			if hasInline {
				return opts, fmt.Errorf("%s does not take a value", name)
			}
			keep := name == "--no-rm"
			opts.Keep = &keep
		case "-h", "--help":
			return opts, errHelpRequested
		default:
			if strings.HasPrefix(arg, "-") && arg != "-" {
				return opts, fmt.Errorf("unknown option %q", arg)
			}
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
	if strings.TrimSpace(opts.Workdir) != "" {
		if _, err := containerWorkdirWith(opts.Workdir, func(string) string { return "" }); err != nil {
			return opts, err
		}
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
// non-KBOX ones are also listed in KBOX_FORWARD_ENV so `kbox run` can pass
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

func stringSlice(value interface{}) ([]string, bool) {
	switch typed := value.(type) {
	case []string:
		return append([]string{}, typed...), true
	case []interface{}:
		values := make([]string, 0, len(typed))
		for _, item := range typed {
			values = append(values, fmt.Sprintf("%v", item))
		}
		return values, true
	default:
		return nil, false
	}
}

// sourceKernelEnv is the env block of the kernelspec being wrapped.
func sourceKernelEnv(source map[string]interface{}) map[string]interface{} {
	if source == nil {
		return nil
	}
	env, _ := source["env"].(map[string]interface{})
	return env
}

// installStartFlags turns install options and the source kernelspec env into
// `kbox run` flags. Source-derived flags come first so explicit install
// options can override them.
func installStartFlags(opts installOptions, sourceEnv map[string]interface{}) ([]string, error) {
	var flags []string

	if raw, ok := sourceEnv[envContainerWorkdir]; ok {
		value := fmt.Sprintf("%v", raw)
		if _, err := containerWorkdirWith(value, func(string) string { return "" }); err != nil {
			return nil, err
		}
		flags = append(flags, "-w", value)
	}
	if raw, ok := sourceEnv[envTransport]; ok {
		value, err := normalizeTransportValue(fmt.Sprintf("%v", raw))
		if err != nil {
			return nil, err
		}
		flags = append(flags, flagTransport, value)
	}
	if raw, ok := sourceEnv[envKBoxRuntime]; ok {
		value, err := normalizeRuntimeValue(fmt.Sprintf("%v", raw))
		if err != nil {
			return nil, err
		}
		flags = append(flags, flagRuntime, value)
	}
	if raw, ok := sourceEnv[envKeepContainer]; ok && keepContainerValue(fmt.Sprintf("%v", raw)) {
		flags = append(flags, "--no-rm")
	}

	var keys []string
	for key := range sourceEnv {
		if key != "" && !isKBoxEnv(key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		flags = append(flags, "-e", key)
	}

	if opts.Runner != "" {
		flags = append(flags, flagRuntime, opts.Runner)
	}
	if opts.Transport != "" {
		flags = append(flags, flagTransport, opts.Transport)
	}
	if opts.Workdir != "" {
		flags = append(flags, "-w", opts.Workdir)
	}
	if opts.Name != "" {
		flags = append(flags, "--name", opts.Name)
	}
	if opts.Keep != nil {
		if *opts.Keep {
			flags = append(flags, "--no-rm")
		} else {
			flags = append(flags, "--rm")
		}
	}
	for _, volume := range opts.Volumes {
		flags = append(flags, "-v", volume.String())
	}
	for _, entry := range opts.Env {
		flags = append(flags, "-e", entry)
	}
	return flags, nil
}

// wrapperArgv builds the argv recorded in a generated kernelspec. Flags come
// before the connection file/image positionals; the kernel command follows the
// delimiter so flags meant for the kernel are never parsed by kbox.
func wrapperArgv(execPath, tag string, flags []string, kernelCmd []string) []string {
	argv := []string{execPath, "run"}
	argv = append(argv, flags...)
	argv = append(argv, "{connection_file}", tag, argvDelimiter)
	for _, arg := range kernelCmd {
		argv = append(argv, strings.ReplaceAll(arg, "{connection_file}", "/connection_file.json"))
	}
	return argv
}
