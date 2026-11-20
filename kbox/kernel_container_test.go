package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeConnectionFile(t *testing.T, dir string) string {
	t.Helper()

	path := filepath.Join(dir, "kernel-123.json")
	config := map[string]interface{}{
		"key":          "abc",
		"ip":           "127.0.0.1",
		"shell_port":   50001,
		"iopub_port":   50002,
		"stdin_port":   50003,
		"hb_port":      50004,
		"control_port": 50005,
	}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestPrepareKernelContainerStagesConnectionFile(t *testing.T) {
	dir := t.TempDir()
	original := writeConnectionFile(t, dir)
	home := filepath.Join(dir, "home")
	for _, key := range []string{"XDG_CACHE_HOME", "LOCALAPPDATA"} {
		t.Setenv(key, filepath.Join(home, ".cache"))
	}
	t.Setenv("HOME", home)
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}

	spec, err := prepareKernelContainer(startRequest{
		ConnectionFile: original,
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "0.0.0.0", containerOptions{StageConnectionFile: true})
	if err != nil {
		t.Fatalf("prepareKernelContainer returned error: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(spec.StagedDir) })

	if spec.StagedDir == "" {
		t.Fatal("expected a staging directory")
	}
	if spec.ConnectionFile == original {
		t.Fatal("staged connection file must not be the original")
	}
	if !strings.HasPrefix(spec.StagedDir, filepath.Join(cache, "kbox")) {
		t.Fatalf("staging directory %q is not under the cache", spec.StagedDir)
	}

	staged, err := os.ReadFile(spec.ConnectionFile)
	if err != nil {
		t.Fatal(err)
	}
	var stagedConfig map[string]interface{}
	if err := json.Unmarshal(staged, &stagedConfig); err != nil {
		t.Fatal(err)
	}
	if stagedConfig["ip"] != "0.0.0.0" {
		t.Fatalf("staged connection file should bind 0.0.0.0, got %v", stagedConfig["ip"])
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(spec.ConnectionFile)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0004 == 0 {
			t.Fatalf("staged connection file must be readable by another UID, got mode %v", info.Mode().Perm())
		}
	}

	// The file Jupyter owns keeps its original content when staging.
	untouched, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	var originalConfig map[string]interface{}
	if err := json.Unmarshal(untouched, &originalConfig); err != nil {
		t.Fatal(err)
	}
	if originalConfig["ip"] != "127.0.0.1" {
		t.Fatalf("original connection file should not be rewritten, got ip %v", originalConfig["ip"])
	}
}

func TestPrepareKernelContainerRewritesInPlace(t *testing.T) {
	path := writeConnectionFile(t, t.TempDir())

	spec, err := prepareKernelContainer(startRequest{
		ConnectionFile: path,
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("prepareKernelContainer returned error: %v", err)
	}
	if spec.ConnectionFile != path || spec.StagedDir != "" {
		t.Fatalf("expected in-place rewrite, got %+v", spec)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var config map[string]interface{}
	if err := json.Unmarshal(data, &config); err != nil {
		t.Fatal(err)
	}
	if config["ip"] != "0.0.0.0" {
		t.Fatalf("expected ip 0.0.0.0, got %v", config["ip"])
	}
}

func TestDirectoryMounts(t *testing.T) {
	spec := &kernelContainer{
		ContainerWorkingDir: "/kbox",
		Volumes:             []bindMount{{Host: "/data", Container: "/workspace"}},
	}
	mounts := spec.directoryMounts()
	if len(mounts) != 1 || mounts[0].Host != "/data" || mounts[0].Container != "/workspace" {
		t.Fatalf("unexpected mounts: %+v", mounts)
	}
}

func TestNoImplicitWorkingDirectoryMount(t *testing.T) {
	spec, err := prepareKernelContainer(startRequest{
		ConnectionFile: writeConnectionFile(t, t.TempDir()),
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	binds := spec.bindMounts()
	if len(binds) != 1 || !strings.HasSuffix(binds[0], ":/connection_file.json") {
		t.Fatalf("only the connection file should be mounted: %v", binds)
	}
	if mounts := spec.directoryMounts(); len(mounts) != 0 {
		t.Fatalf("no directory should be mounted implicitly: %+v", mounts)
	}
}

func TestContainerWorkdir(t *testing.T) {
	cases := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "default", value: "", want: defaultContainerWorkdir},
		{name: "custom", value: "/workspace/", want: "/workspace"},
		{name: "relative", value: "workspace", wantErr: true},
		{name: "root", value: "/", wantErr: true},
		{name: "connection file", value: "/connection_file.json", wantErr: true},
		{name: "under connection file", value: "/connection_file.json/data", wantErr: true},
		{name: "colon", value: "/work:space", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(envContainerWorkdir, tc.value)
			got, err := containerWorkdir(os.Getenv)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("containerWorkdir(%q) = %q, want %q", tc.value, got, tc.want)
			}
		})
	}
}

func TestPrepareKernelContainerUsesContainerWorkdir(t *testing.T) {
	t.Setenv(envContainerWorkdir, "/workspace")

	spec, err := prepareKernelContainer(startRequest{
		ConnectionFile: writeConnectionFile(t, t.TempDir()),
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("prepareKernelContainer returned error: %v", err)
	}
	if spec.ContainerWorkingDir != "/workspace" {
		t.Fatalf("unexpected container working directory: %q", spec.ContainerWorkingDir)
	}
}

func TestPrepareKernelContainerMakesConnectionFileReadable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix file modes")
	}

	path := writeConnectionFile(t, t.TempDir())
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := prepareKernelContainer(startRequest{
		ConnectionFile: path,
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "127.0.0.1", containerOptions{}); err != nil {
		t.Fatalf("prepareKernelContainer returned error: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0004 == 0 {
		t.Fatalf("connection file must be readable by a different container UID, got mode %v", info.Mode().Perm())
	}
}

func TestForwardedContainerEnv(t *testing.T) {
	t.Setenv(envForward, `["FOO","EMPTY","MISSING","KBOX_RUNTIME","BAD=KEY"]`)
	t.Setenv("FOO", "bar")
	t.Setenv("EMPTY", "")
	t.Setenv("KBOX_RUNTIME", "podman")
	t.Setenv("BAD", "ignored")

	env, err := forwardedContainerEnv(os.Getenv, os.LookupEnv)
	if err != nil {
		t.Fatalf("forwardedContainerEnv returned error: %v", err)
	}

	want := []string{"EMPTY=", "FOO=bar"}
	if len(env) != len(want) {
		t.Fatalf("unexpected environment: %v", env)
	}
	for i := range want {
		if env[i] != want[i] {
			t.Fatalf("unexpected environment: %v", env)
		}
	}
}

func TestForwardedContainerEnvInvalidMarker(t *testing.T) {
	t.Setenv(envForward, "not-json")

	if _, err := forwardedContainerEnv(os.Getenv, os.LookupEnv); err == nil {
		t.Fatal("expected an error for an invalid marker")
	}
}

func TestPrepareKernelContainerForwardsEnv(t *testing.T) {
	t.Setenv(envForward, `["FOO"]`)
	t.Setenv("FOO", "bar")

	spec, err := prepareKernelContainer(startRequest{
		ConnectionFile: writeConnectionFile(t, t.TempDir()),
		Image:          "my-image:latest",
		Command:        []string{"python"},
	}, "127.0.0.1", containerOptions{})
	if err != nil {
		t.Fatalf("prepareKernelContainer returned error: %v", err)
	}
	if len(spec.Env) != 1 || spec.Env[0] != "FOO=bar" {
		t.Fatalf("unexpected container environment: %v", spec.Env)
	}
}

func TestContainerFailureHints(t *testing.T) {
	if hints := containerFailureHints("standard_init_linux.go: exec format error"); len(hints) == 0 ||
		!strings.Contains(hints[0], "Rosetta") {
		t.Fatalf("expected an architecture hint, got %v", hints)
	}
	if hints := containerFailureHints("open /connection_file.json: permission denied"); len(hints) == 0 ||
		!strings.Contains(hints[0], "shared directories") {
		t.Fatalf("expected a mount hint, got %v", hints)
	}
	if hints := containerFailureHints("ModuleNotFoundError: No module named 'ipykernel'"); len(hints) != 0 {
		t.Fatalf("unexpected hints: %v", hints)
	}
}

func TestShouldStageConnectionFile(t *testing.T) {
	if shouldStageConnectionFile(RuntimeDocker) {
		t.Fatal("Docker must use the original connection file path")
	}
	if !isMacOS() && shouldStageConnectionFile(RuntimePodman) {
		t.Fatal("Podman should only stage the connection file on macOS")
	}
}
