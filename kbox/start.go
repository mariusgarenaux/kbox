package main

import (
	"fmt"
	"os"
	"sort"
	"strings"
)

const (
	// argvDelimiter separates kbox options from the kernel command. "--argv"
	// stays the canonical spelling; "--cmd" and "--" are accepted as aliases.
	argvDelimiter = "--argv"

	flagRuntime   = "--runtime"
	flagTransport = "--transport"
)

// bindMount is a user-supplied -v/--volume specification.
type bindMount struct {
	Host      string
	Container string
	Options   string
}

func (m bindMount) String() string {
	mount := m.Host + ":" + m.Container
	if m.Options != "" {
		mount += ":" + m.Options
	}
	return mount
}

// startRequest is the engine-neutral description of one `kbox run` call.
// Flags are resolved into it before either transport sees the request.
type startRequest struct {
	ConnectionFile string
	Image          string
	Command        []string

	Volumes []bindMount
	Env     []string // -e/--env entries: KEY=VALUE or bare KEY
	Workdir string   // container workdir override; empty means env/default
	Name    string   // container name override; empty means derived
	Keep    *bool    // nil means use KBOX_KEEP_CONTAINER
}

// startOptions is the parsed CLI input; it embeds the request passed to the
// container client and the host-side engine selection flags.
type startOptions struct {
	startRequest
	Runtime   string
	Transport string
}

// parseStartArgs parses `kbox run [OPTIONS] <connection_file> <image>
// --argv <kernel command...>`. Options may appear before or between the two
// positionals; everything after the delimiter belongs to the kernel command.
func parseStartArgs(args []string) (startOptions, error) {
	var opts startOptions
	var positional []string
	commandFound := false

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if isArgvDelimiter(arg) {
			if i+1 >= len(args) {
				return opts, fmt.Errorf("%s requires at least one argument", arg)
			}
			opts.Command = append([]string{}, args[i+1:]...)
			commandFound = true
			break
		}

		name, inline, hasInline := splitLongFlag(arg)
		switch name {
		case "-h", "--help":
			return opts, errHelpRequested
		case "--rm", "--no-rm":
			if hasInline {
				return opts, fmt.Errorf("%s does not take a value", name)
			}
			keep := name == "--no-rm"
			opts.Keep = &keep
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
		case flagRuntime:
			value, err := flagValue(args, &i, name, inline, hasInline)
			if err != nil {
				return opts, err
			}
			normalized, err := normalizeRuntimeValue(value)
			if err != nil {
				return opts, err
			}
			opts.Runtime = normalized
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
		default:
			if strings.HasPrefix(arg, "-") && arg != "-" {
				return opts, fmt.Errorf("unknown option %q", arg)
			}
			positional = append(positional, arg)
		}
	}

	if !commandFound {
		return opts, fmt.Errorf("%s flag is required to separate kbox options from the kernel command", argvDelimiter)
	}
	if len(positional) != 2 {
		return opts, fmt.Errorf("run requires a connection file and an image, got %d positional argument(s)", len(positional))
	}
	if strings.TrimSpace(positional[0]) == "" || strings.TrimSpace(positional[1]) == "" {
		return opts, fmt.Errorf("connection file and image must not be empty")
	}

	opts.ConnectionFile = positional[0]
	opts.Image = positional[1]

	if strings.TrimSpace(opts.Workdir) != "" {
		if _, err := containerWorkdirWith(opts.Workdir, func(string) string { return "" }); err != nil {
			return opts, err
		}
	}
	return opts, nil
}

func isArgvDelimiter(arg string) bool {
	switch arg {
	case argvDelimiter, "--cmd", "--":
		return true
	default:
		return false
	}
}

// splitLongFlag accepts both "--flag value" and "--flag=value". Short flags
// (-v, -e, -w) only take the separate-value form, like the engine CLIs.
func splitLongFlag(arg string) (name string, inline string, hasInline bool) {
	if !strings.HasPrefix(arg, "--") {
		return arg, "", false
	}
	if idx := strings.Index(arg, "="); idx > 0 {
		return arg[:idx], arg[idx+1:], true
	}
	return arg, "", false
}

func flagValue(args []string, i *int, name string, inline string, hasInline bool) (string, error) {
	if hasInline {
		return inline, nil
	}
	if *i+1 >= len(args) {
		return "", fmt.Errorf("%s requires a value", name)
	}
	*i++
	return args[*i], nil
}

func normalizeRuntimeValue(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch RuntimeKind(value) {
	case RuntimeAuto, RuntimeDocker, RuntimePodman:
		return value, nil
	default:
		return "", fmt.Errorf("invalid --runtime %q: expected docker, podman or auto", raw)
	}
}

func normalizeTransportValue(raw string) (string, error) {
	value := strings.ToLower(strings.TrimSpace(raw))
	switch TransportKind(value) {
	case TransportAuto, TransportAPI, TransportCLI:
		return value, nil
	default:
		return "", fmt.Errorf("invalid --transport %q: expected auto, api or cli", raw)
	}
}

// parseVolumeMount validates a -v/--volume value. The container path is the
// last absolute component, so host paths with a Windows drive letter work too.
func parseVolumeMount(raw string) (bindMount, error) {
	spec := strings.TrimSpace(raw)
	core := spec
	options := ""
	if idx := strings.LastIndex(spec, ":"); idx >= 0 {
		candidate := spec[idx+1:]
		if isVolumeOption(candidate) {
			options = candidate
			core = spec[:idx]
		}
	}

	host, container := "", ""
	for idx := strings.LastIndex(core, ":"); idx >= 0; idx = strings.LastIndex(core[:idx], ":") {
		if isAbsoluteVolumePath(core[idx+1:]) {
			host, container = core[:idx], core[idx+1:]
			break
		}
	}
	if host == "" || container == "" {
		return bindMount{}, fmt.Errorf("invalid bind mount %q: expected host:container[:options]", raw)
	}
	if strings.ContainsAny(host, "\x00") {
		return bindMount{}, fmt.Errorf("invalid bind mount %q: bad host path", raw)
	}
	if strings.ContainsAny(container, "\x00") {
		return bindMount{}, fmt.Errorf("invalid bind mount %q: bad container path", raw)
	}
	if err := validateContainerPath(container); err != nil {
		return bindMount{}, fmt.Errorf("invalid bind mount %q: %w", raw, err)
	}
	if options != "" && !isVolumeOption(options) {
		return bindMount{}, fmt.Errorf("invalid bind mount %q: bad options %q", raw, options)
	}
	return bindMount{Host: host, Container: container, Options: options}, nil
}

// isVolumeOption only accepts plain option words; a path fragment such as
// "\\data" must never be mistaken for a mount option.
func isVolumeOption(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && r != ',' {
			return false
		}
	}
	return true
}

func isAbsoluteVolumePath(value string) bool {
	if strings.HasPrefix(value, "/") {
		return true
	}
	return len(value) >= 3 && value[1] == ':' && (value[2] == '/' || value[2] == '\\')
}

// mergeContainerEnv combines the variables from KBOX_FORWARD_ENV with -e
// entries. Later -e values win, and bare KEY entries are read from the host
// environment, just like docker/podman.
func mergeContainerEnv(auto []string, extra []string, lookupEnv func(string) (string, bool)) ([]string, error) {
	values := make(map[string]string, len(auto)+len(extra))
	for _, entry := range auto {
		key, value, ok := strings.Cut(entry, "=")
		if ok && key != "" {
			values[key] = value
		}
	}

	for _, entry := range extra {
		key, value, hasValue := strings.Cut(entry, "=")
		if err := validateEnvKey(key); err != nil {
			return nil, err
		}
		if isKBoxEnv(key) {
			return nil, fmt.Errorf("%s configures kbox itself and cannot be forwarded with -e", key)
		}
		if !hasValue {
			resolved, ok := lookupEnv(key)
			if !ok {
				continue
			}
			value = resolved
		}
		values[key] = value
	}

	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	env := make([]string, 0, len(keys))
	for _, key := range keys {
		env = append(env, key+"="+values[key])
	}
	return env, nil
}

func validateEnvEntries(entries []string) error {
	_, err := mergeContainerEnv(nil, entries, func(string) (string, bool) { return "", true })
	return err
}

func validateEnvKey(key string) error {
	if key == "" {
		return fmt.Errorf("empty environment variable name in -e")
	}
	for i, r := range key {
		valid := r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') ||
			(i > 0 && r >= '0' && r <= '9')
		if !valid {
			return fmt.Errorf("invalid environment variable name %q in -e", key)
		}
	}
	return nil
}

func validateContainerName(name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("--name requires a non-empty value")
	}
	for i, r := range name {
		valid := r == '-' || r == '_' || r == '.' ||
			(r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')
		if i == 0 && (r == '-' || r == '_' || r == '.') {
			valid = false
		}
		if !valid {
			return fmt.Errorf("invalid container name %q", name)
		}
	}
	return nil
}

// envWithOverrides lets --runtime/--transport win over the corresponding
// KBOX_* variables without mutating the process environment.
func envWithOverrides(opts clientOptions) func(string) string {
	return func(key string) string {
		var override string
		switch key {
		case envKBoxRuntime:
			override = opts.Runtime
		case envTransport:
			override = opts.Transport
		}
		if strings.TrimSpace(override) != "" {
			return override
		}
		return os.Getenv(key)
	}
}
