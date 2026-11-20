package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKernelSpecEnv(t *testing.T) {
	source := map[string]interface{}{
		"env": map[string]interface{}{
			"FOO":            "bar",
			"EMPTY":          "",
			"KBOX_TRANSPORT": "cli",
			envForward:       `["INJECTED"]`,
		},
	}

	env := kernelSpecEnv(source, "podman")

	if env["FOO"] != "bar" || env["EMPTY"] != "" {
		t.Fatalf("source variables were not preserved: %+v", env)
	}
	if env["KBOX_TRANSPORT"] != "cli" {
		t.Fatalf("KBOX_* variables should stay available to kbox: %+v", env)
	}
	if env["KBOX_RUNTIME"] != "podman" {
		t.Fatalf("runner was not pinned: %+v", env)
	}

	var forwarded []string
	if err := json.Unmarshal([]byte(env[envForward]), &forwarded); err != nil {
		t.Fatalf("%s is not valid JSON: %v", envForward, err)
	}
	want := []string{"EMPTY", "FOO"}
	if len(forwarded) != len(want) {
		t.Fatalf("unexpected forwarded variables: %v", forwarded)
	}
	for i := range want {
		if forwarded[i] != want[i] {
			t.Fatalf("unexpected forwarded variables: %v", forwarded)
		}
	}
}

func TestKernelSpecEnvWithoutSourceEnv(t *testing.T) {
	env := kernelSpecEnv(nil, "")
	if len(env) != 0 {
		t.Fatalf("expected an empty env block, got %+v", env)
	}
}

func TestParseInstallArgs(t *testing.T) {
	t.Run("image and kernel", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{"my-image:latest", "python3"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Tag != "my-image:latest" || opts.KernelInput != "python3" {
			t.Fatalf("unexpected options: %+v", opts)
		}
		if opts.KernelName != "" || opts.Runner != "" {
			t.Fatalf("expected empty name and runner: %+v", opts)
		}
	})

	t.Run("kernel name", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{"my-image", "python3", "kbox-py"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.KernelName != "kbox-py" {
			t.Fatalf("unexpected kernel name: %q", opts.KernelName)
		}
	})

	t.Run("runner before positionals", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{"--runner", "podman", "my-image", "python3"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Runner != "podman" || opts.Tag != "my-image" || opts.KernelInput != "python3" {
			t.Fatalf("unexpected options: %+v", opts)
		}
	})

	t.Run("runner=value after positionals", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{"my-image", "python3", "kbox-py", "--runner=DOCKER"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Runner != "docker" || opts.KernelName != "kbox-py" {
			t.Fatalf("unexpected options: %+v", opts)
		}
	})

	t.Run("runner auto", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{"my-image", "python3", "--runner", "auto"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Runner != "auto" {
			t.Fatalf("unexpected runner: %q", opts.Runner)
		}
	})

	t.Run("invalid runner", func(t *testing.T) {
		_, err := parseInstallArgs([]string{"--runner", "containerd", "my-image", "python3"})
		if err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("runner without value", func(t *testing.T) {
		for _, args := range [][]string{
			{"my-image", "python3", "--runner"},
			{"my-image", "python3", "--runner="},
		} {
			if _, err := parseInstallArgs(args); err == nil {
				t.Fatalf("expected an error for %v", args)
			}
		}
	})

	t.Run("unknown option", func(t *testing.T) {
		if _, err := parseInstallArgs([]string{"--bogus", "my-image", "python3"}); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("missing positional arguments", func(t *testing.T) {
		if _, err := parseInstallArgs([]string{"my-image"}); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("too many arguments", func(t *testing.T) {
		if _, err := parseInstallArgs([]string{"my-image", "python3", "name", "extra"}); err == nil {
			t.Fatal("expected an error")
		}
	})

	t.Run("help", func(t *testing.T) {
		if _, err := parseInstallArgs([]string{"--help"}); err != errHelpRequested {
			t.Fatalf("expected errHelpRequested, got %v", err)
		}
	})

	t.Run("container flags", func(t *testing.T) {
		opts, err := parseInstallArgs([]string{
			"my-image", "python3", "-v", "/data:/data:ro", "-e", "FOO=bar",
			"-w", "/workspace", "--name", "custom", "--no-rm",
			"--runtime", "podman", "--transport=cli",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(opts.Volumes) != 1 || opts.Volumes[0].String() != "/data:/data:ro" {
			t.Fatalf("unexpected volumes: %+v", opts.Volumes)
		}
		if strings.Join(opts.Env, ",") != "FOO=bar" || opts.Workdir != "/workspace" {
			t.Fatalf("unexpected env/workdir: %+v", opts)
		}
		if opts.Name != "custom" || opts.Keep == nil || !*opts.Keep {
			t.Fatalf("unexpected name/keep: %+v", opts)
		}
		if opts.Runner != "podman" || opts.Transport != "cli" {
			t.Fatalf("unexpected engine flags: %+v", opts)
		}
	})

	t.Run("invalid container flags", func(t *testing.T) {
		for _, args := range [][]string{
			{"my-image", "python3", "-v", "nocolon"},
			{"my-image", "python3", "-e", "KBOX_RUNTIME=podman"},
			{"my-image", "python3", "-w", "relative"},
			{"my-image", "python3", "--name", "bad name"},
			{"my-image", "python3", "--transport", "ssh"},
		} {
			if _, err := parseInstallArgs(args); err == nil {
				t.Fatalf("expected an error for %v", args)
			}
		}
	})
}

func TestWrapperArgv(t *testing.T) {
	argv := wrapperArgv("/usr/bin/kbox", "my-image:latest",
		[]string{"--runtime", "podman", "-e", "FOO", "-w", "/workspace"},
		[]string{"python", "-m", "ipykernel_launcher", "-f", "{connection_file}"})

	want := strings.Join([]string{
		"/usr/bin/kbox", "run", "--runtime", "podman", "-e", "FOO", "-w", "/workspace",
		"{connection_file}", "my-image:latest", "--argv",
		"python", "-m", "ipykernel_launcher", "-f", "/connection_file.json",
	}, "\x00")
	if strings.Join(argv, "\x00") != want {
		t.Fatalf("unexpected argv: %v", argv)
	}

	parsed, err := parseStartArgs(argv[2:])
	if err != nil {
		t.Fatalf("generated argv is not parseable: %v", err)
	}
	if parsed.Runtime != "podman" || parsed.Workdir != "/workspace" || strings.Join(parsed.Env, ",") != "FOO" {
		t.Fatalf("generated flags were lost: %+v", parsed)
	}
	if parsed.ConnectionFile != "{connection_file}" || parsed.Image != "my-image:latest" {
		t.Fatalf("generated positionals were lost: %+v", parsed.startRequest)
	}
}

func TestInstallForwardsRunFlagsToKernelspec(t *testing.T) {
	opts, err := parseInstallArgs([]string{
		"-v", "/data:/data:ro", "-e", "FOO=bar", "-w", "/workspace",
		"--name", "custom", "--no-rm", "--runtime", "podman", "--transport", "cli",
		"my-image:latest", "python3",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	flags, err := installStartFlags(opts, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	argv := wrapperArgv("/usr/bin/kbox", opts.Tag, flags,
		[]string{"python", "-m", "ipykernel_launcher", "-f", "{connection_file}"})

	if argv[1] != "run" {
		t.Fatalf("kernelspec should call kbox run, got %v", argv)
	}
	// The generated argv must be a valid `kbox run` invocation with the same
	// options the user passed to `kbox install`.
	parsed, err := parseStartArgs(argv[2:])
	if err != nil {
		t.Fatalf("generated argv is not parseable: %v", err)
	}
	if len(parsed.Volumes) != 1 || parsed.Volumes[0].String() != "/data:/data:ro" {
		t.Fatalf("volume was not forwarded: %v", parsed.Volumes)
	}
	if strings.Join(parsed.Env, ",") != "FOO=bar" || parsed.Workdir != "/workspace" {
		t.Fatalf("env/workdir were not forwarded: %+v", parsed.startRequest)
	}
	if parsed.Name != "custom" || parsed.Keep == nil || !*parsed.Keep {
		t.Fatalf("name/keep were not forwarded: %+v", parsed.startRequest)
	}
	if parsed.Runtime != "podman" || parsed.Transport != "cli" {
		t.Fatalf("engine flags were not forwarded: %+v", parsed)
	}
	if parsed.ConnectionFile != "{connection_file}" || parsed.Image != "my-image:latest" {
		t.Fatalf("positionals were lost: %+v", parsed.startRequest)
	}
	if strings.Join(parsed.Command, " ") != "python -m ipykernel_launcher -f /connection_file.json" {
		t.Fatalf("kernel command was lost: %v", parsed.Command)
	}
}

func TestInstallStartFlags(t *testing.T) {
	source := map[string]interface{}{
		"env": map[string]interface{}{
			"FOO":               "bar",
			envContainerWorkdir: "/source-workdir",
			envKBoxRuntime:      "podman",
			envTransport:        "cli",
			envKeepContainer:    "1",
			envForward:          `["INJECTED"]`,
		},
	}
	opts := installOptions{
		Runner:    "docker",
		Transport: "api",
		Workdir:   "/cli-workdir",
		Volumes:   []bindMount{{Host: "/data", Container: "/data"}},
		Env:       []string{"EXTRA=1"},
	}
	flags, err := installStartFlags(opts, sourceKernelEnv(source))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	joined := strings.Join(flags, "\x00")
	for _, want := range []string{
		"-w\x00/source-workdir", "-w\x00/cli-workdir",
		"--runtime\x00podman", "--runtime\x00docker",
		"--transport\x00cli", "--transport\x00api",
		"--no-rm", "-e\x00FOO", "-v\x00/data:/data", "-e\x00EXTRA=1",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("flags missing %q: %v", want, flags)
		}
	}
	if strings.Contains(joined, envForward) {
		t.Fatalf("KBOX_* variables must not be forwarded: %v", flags)
	}
}
