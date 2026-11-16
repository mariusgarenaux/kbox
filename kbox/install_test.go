package main

import "testing"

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
}
