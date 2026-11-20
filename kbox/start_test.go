package main

import (
	"strings"
	"testing"
)

func TestParseStartArgs(t *testing.T) {
	t.Run("positionals and kernel command", func(t *testing.T) {
		opts, err := parseStartArgs([]string{
			"conn.json", "my-image:latest", "--argv", "python", "-m", "ipykernel_launcher", "-f", "/connection_file.json",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.ConnectionFile != "conn.json" || opts.Image != "my-image:latest" {
			t.Fatalf("unexpected positionals: %+v", opts.startRequest)
		}
		want := []string{"python", "-m", "ipykernel_launcher", "-f", "/connection_file.json"}
		if strings.Join(opts.Command, " ") != strings.Join(want, " ") {
			t.Fatalf("unexpected kernel command: %v", opts.Command)
		}
		if opts.Keep != nil || opts.Runtime != "" || opts.Transport != "" {
			t.Fatalf("unexpected flags: %+v", opts)
		}
	})

	t.Run("flags before and after positionals", func(t *testing.T) {
		opts, err := parseStartArgs([]string{
			"-v", "/data:/data:ro", "--env=FOO=bar", "-e", "EMPTY",
			"conn.json", "my-image:latest",
			"--workdir", "/workspace", "--name", "kernel-1",
			"--runtime=podman", "--transport", "cli", "--rm",
			"--argv", "python",
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(opts.Volumes) != 1 || opts.Volumes[0].String() != "/data:/data:ro" {
			t.Fatalf("unexpected volumes: %+v", opts.Volumes)
		}
		if strings.Join(opts.Env, ",") != "FOO=bar,EMPTY" {
			t.Fatalf("unexpected env entries: %v", opts.Env)
		}
		if opts.Workdir != "/workspace" || opts.Name != "kernel-1" {
			t.Fatalf("unexpected workdir/name: %+v", opts.startRequest)
		}
		if opts.Runtime != "podman" || opts.Transport != "cli" {
			t.Fatalf("unexpected engine flags: %+v", opts)
		}
		if opts.Keep == nil || *opts.Keep {
			t.Fatalf("--rm should disable keep, got %+v", opts.Keep)
		}
	})

	t.Run("no-rm and delimiter alias", func(t *testing.T) {
		opts, err := parseStartArgs([]string{"conn.json", "img", "--no-rm", "--", "bash", "-c", "echo hi"})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if opts.Keep == nil || !*opts.Keep {
			t.Fatalf("--no-rm should keep the container, got %+v", opts.Keep)
		}
		if strings.Join(opts.Command, " ") != "bash -c echo hi" {
			t.Fatalf("unexpected command: %v", opts.Command)
		}
	})

	t.Run("help", func(t *testing.T) {
		if _, err := parseStartArgs([]string{"--help"}); err != errHelpRequested {
			t.Fatalf("expected errHelpRequested, got %v", err)
		}
	})

	errors := []struct {
		name string
		args []string
	}{
		{"missing delimiter", []string{"conn.json", "img", "python"}},
		{"empty command", []string{"conn.json", "img", "--argv"}},
		{"missing positional", []string{"img", "--argv", "python"}},
		{"extra positional", []string{"conn.json", "img", "extra", "--argv", "python"}},
		{"unknown flag", []string{"--bogus", "conn.json", "img", "--argv", "python"}},
		{"missing value", []string{"conn.json", "img", "-v", "--argv", "python"}},
		{"invalid runtime", []string{"conn.json", "img", "--runtime", "containerd", "--argv", "python"}},
		{"invalid transport", []string{"conn.json", "img", "--transport", "ssh", "--argv", "python"}},
		{"invalid volume", []string{"conn.json", "img", "-v", "nocolon", "--argv", "python"}},
		{"invalid env", []string{"conn.json", "img", "-e", "BAD KEY=x", "--argv", "python"}},
		{"kbox env", []string{"conn.json", "img", "-e", "KBOX_RUNTIME=podman", "--argv", "python"}},
		{"invalid workdir", []string{"conn.json", "img", "-w", "relative", "--argv", "python"}},
		{"invalid name", []string{"conn.json", "img", "--name", "bad name", "--argv", "python"}},
	}
	for _, tc := range errors {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseStartArgs(tc.args); err == nil {
				t.Fatalf("expected an error for %v", tc.args)
			}
		})
	}
}

func TestParseVolumeMount(t *testing.T) {
	cases := []struct {
		spec string
		want string
	}{
		{"/host/data:/workspace", "/host/data:/workspace"},
		{"/host/data:/workspace:ro", "/host/data:/workspace:ro"},
		{`C:\Users\me:/workspace:z`, `C:\Users\me:/workspace:z`},
		{`/host:C:\data`, `/host:C:\data`},
	}
	for _, tc := range cases {
		mount, err := parseVolumeMount(tc.spec)
		if err != nil {
			t.Fatalf("parseVolumeMount(%q) returned error: %v", tc.spec, err)
		}
		if mount.String() != tc.want {
			t.Fatalf("parseVolumeMount(%q) = %q, want %q", tc.spec, mount.String(), tc.want)
		}
	}

	for _, spec := range []string{"nocolon", "/host:relative", "/host:/", "/host:/connection_file.json"} {
		if _, err := parseVolumeMount(spec); err == nil {
			t.Fatalf("expected an error for %q", spec)
		}
	}
}

func TestMergeContainerEnv(t *testing.T) {
	t.Setenv("EXTRA", "from-host")
	env, err := mergeContainerEnv(
		[]string{"A=1", "B=2"},
		[]string{"B=3", "EXTRA", "MISSING"},
		func(key string) (string, bool) {
			if key == "EXTRA" {
				return "from-host", true
			}
			return "", false
		},
	)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := []string{"A=1", "B=3", "EXTRA=from-host"}
	if strings.Join(env, ",") != strings.Join(want, ",") {
		t.Fatalf("unexpected environment: %v", env)
	}

	for _, invalid := range []string{"KBOX_RUNTIME=podman", "BAD KEY=x", "=value"} {
		if _, err := mergeContainerEnv(nil, []string{invalid}, func(string) (string, bool) { return "", true }); err == nil {
			t.Fatalf("expected an error for %q", invalid)
		}
	}
}

func TestContainerWorkdirFlagPrecedence(t *testing.T) {
	t.Setenv(envContainerWorkdir, "/from-env")
	if got, err := containerWorkdirWith("/from-flag", func(string) string { return "/from-env" }); err != nil || got != "/from-flag" {
		t.Fatalf("flag should win: %q, %v", got, err)
	}
	if got, err := containerWorkdirWith("", func(string) string { return "/from-env" }); err != nil || got != "/from-env" {
		t.Fatalf("env fallback failed: %q, %v", got, err)
	}
}

func TestPrepareKernelContainerWithFlags(t *testing.T) {
	t.Setenv(envForward, `["FOO"]`)
	t.Setenv("FOO", "from-env")
	t.Setenv("BAR", "from-host")

	req := startRequest{
		ConnectionFile: writeConnectionFile(t, t.TempDir()),
		Image:          "my-image:latest",
		Command:        []string{"python"},
		Env:            []string{"FOO=from-flag", "BAR"},
		Workdir:        "/work",
		Name:           "custom-kernel",
		Volumes: []bindMount{
			{Host: "/override", Container: "/work"},
			{Host: "/extra", Container: "/extra", Options: "ro"},
		},
	}
	spec, err := prepareKernelContainer(req, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if spec.Name != "custom-kernel" || spec.ContainerWorkingDir != "/work" {
		t.Fatalf("unexpected spec: %+v", spec)
	}
	if strings.Join(spec.Env, ",") != "BAR=from-host,FOO=from-flag" {
		t.Fatalf("unexpected environment: %v", spec.Env)
	}
	wantBinds := []string{
		spec.ConnectionFile + ":/connection_file.json",
		"/override:/work",
		"/extra:/extra:ro",
	}
	if strings.Join(spec.bindMounts(), ",") != strings.Join(wantBinds, ",") {
		t.Fatalf("unexpected binds: %v", spec.bindMounts())
	}
	mounts := spec.directoryMounts()
	if len(mounts) != 2 || mounts[0].Host != "/override" || mounts[1].Container != "/extra" {
		t.Fatalf("unexpected directory mounts: %+v", mounts)
	}

	// Without any -v flag, only the connection file is mounted.
	req.Volumes = nil
	spec, err = prepareKernelContainer(req, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(spec.bindMounts()) != 1 || len(spec.directoryMounts()) != 0 {
		t.Fatalf("unexpected implicit mounts: %v", spec.bindMounts())
	}
}

func TestClientOptionsOverrideEnv(t *testing.T) {
	t.Setenv(envTransport, "not-a-transport")
	t.Setenv(envKBoxRuntime, "docker")

	getenv := envWithOverrides(clientOptions{Runtime: "podman", Transport: "cli"})
	transport, err := parseTransportWith(getenv)
	if err != nil || transport != TransportCLI {
		t.Fatalf("--transport did not override %s: %q, %v", envTransport, transport, err)
	}
	runtime, err := requestedRuntimeWith(getenv)
	if err != nil || runtime != RuntimePodman {
		t.Fatalf("--runtime did not override %s: %q, %v", envKBoxRuntime, runtime, err)
	}

	// Unrelated variables still come from the environment.
	t.Setenv("KBOX_UNRELATED", "kept")
	if getenv("KBOX_UNRELATED") != "kept" {
		t.Fatal("envWithOverrides must pass through unrelated variables")
	}
}

func TestBuildCLIRunArgsWithVolumes(t *testing.T) {
	spec := &kernelContainer{
		ConnectionFile:      "/tmp/kernel.json",
		Name:                "custom-kernel",
		Image:               "my-image:latest",
		ContainerWorkingDir: "/workspace",
		Volumes:             []bindMount{{Host: "/extra", Container: "/extra", Options: "ro"}},
	}
	args := buildCLIRunArgs(spec, false)
	joined := strings.Join(args, " ")
	for _, want := range []string{"--name custom-kernel", "-v /tmp/kernel.json:/connection_file.json", "-v /extra:/extra:ro"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("arguments missing %q: %s", want, joined)
		}
	}
	if strings.Contains(joined, "/home/me/project:/workspace") {
		t.Fatalf("host working directory should not be mounted: %s", joined)
	}
}
