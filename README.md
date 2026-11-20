# KBox

KBox is a lightweight utility written in **Go**, distributed as a **single standalone binary**. It enables you to run Jupyter kernels inside Docker or Podman containers while maintaining a seamless connection via your preferred Jupyter frontend (e.g., Jupyter Notebooks, JupyterLab, or VS Code).

By wrapping the kernel execution in a container, KBox provides:
- **Host Independence**: The host machine does not need to have the kernel runtime installed (e.g., you don't need Python or Bash installed on your host to run a Python or Bash kernel). Everything is fully containerized.
- **Isolated Execution**: Run any kernel (Python, Bash, AI agents, etc.) in a fully containerized environment.
- **Simplified Management**: Easily switch between different environment images and kernel versions without polluting your host machine.
- **Automatic Lifecycle**: Containers are automatically started when the kernel is launched and removed when the notebook is closed.

## Getting Started

### 1. Installation
Download pre-compiled binaries from [https://github.com/mariusgarenaux/kbox/releases](https://github.com/mariusgarenaux/kbox/releases).

Or re-compile the project :

```bash
git clone https://github.com/mariusgarenaux/kbox
cd kbox/kbox
go build -o ../dist/kbox .
```

To build the release binaries for all supported platforms, run this from the repository root:

```bash
cd kbox
VERSION=v0.1.0
mkdir -p ../dist
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os="${target%/*}"
  arch="${target#*/}"
  ext=""
  [ "$os" = "windows" ] && ext=".exe"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
    -trimpath -ldflags "-s -w -X main.version=$VERSION" \
    -o "../dist/kbox-$os-$arch$ext" .
done
```

This writes the standalone binaries to `dist/` (for example `dist/kbox-linux-amd64` and `dist/kbox-windows-amd64.exe`). The version passed with `-X main.version` is the one reported by `kbox doctor`.

### 2. Container Runtime (Docker or Podman)
KBox can reach the engine in two ways, selected with `KBOX_TRANSPORT`:

- **`api`** (default preference): talk to the Docker-compatible HTTP API. This needs a running Docker daemon or Podman service socket.
- **`cli`**: run the engine's own CLI (`podman` or `docker`). On Linux this works with plain Podman without enabling `podman.socket`, because Podman is daemonless.
- **`auto`** (default): use the API when it answers; for Podman only, fall back to the `podman` CLI when no API endpoint is reachable. Docker always uses its API, so a dead Docker daemon is still an error.

The image must exist in the engine you use. Both transports run from the same single KBox binary; the CLI transport only needs the engine's own executable.

#### API transport
- **Docker**: uses `DOCKER_HOST` if set, otherwise `/var/run/docker.sock`, `$XDG_RUNTIME_DIR/docker.sock`, or the socket used by Docker Desktop, Colima, OrbStack, Rancher Desktop and Lima under your home directory (for example `~/.docker/run/docker.sock` on macOS).
- **Podman**: uses `CONTAINER_HOST` if set, otherwise the Podman service socket (`$XDG_RUNTIME_DIR/podman/podman.sock`, `/run/user/<uid>/podman/podman.sock`, `/run/podman/podman.sock`, Podman Desktop's forwarded socket, or the `podman machine` socket under `$TMPDIR/podman/`). On a rootless Linux Podman, start it with `systemctl --user enable --now podman.socket`, or run `podman system service --time=0`.

An endpoint set explicitly through `DOCKER_HOST` or `CONTAINER_HOST` is never silently replaced by a local CLI: if it is unreachable, KBox reports the error.

#### CLI transport
Pass `--transport cli` to `kbox run` (or set `KBOX_TRANSPORT=cli`) to always use the CLI. With the default `auto` runtime the `podman` CLI is preferred; pass `--runtime docker` (or set `KBOX_RUNTIME=docker`) if you want the `docker` CLI instead. The binary is looked up in `PATH`, which can be minimal for Jupyter started as a systemd service. Point KBox at `podman` or `docker` explicitly if needed:

```bash
KBOX_PODMAN_BIN=/usr/bin/podman KBOX_TRANSPORT=cli ./kbox ...
KBOX_DOCKER_BIN=/usr/bin/docker KBOX_RUNTIME=docker KBOX_TRANSPORT=cli ./kbox ...
```

On macOS and Windows the CLI still drives the Podman VM, so start it first with `podman machine start`. The VM must share the project directory and the Jupyter connection file (the home directory is shared by default).

`podman run -d` returns as soon as the container is created, so a kernel that fails immediately (missing executable, unreadable connection file, SELinux denial) would otherwise look like a successful start. KBox checks the container state right after starting it and reports the exit code plus the last log lines if it is already gone. Because containers are auto-removed by default, pass `--no-rm` (or set `KBOX_KEEP_CONTAINER=1`) to keep the failed container, then inspect it:

```bash
./kbox run --no-rm --transport cli ...
podman logs <container-id>
podman rm -f <container-id>
```

On SELinux-enforcing systems (Fedora, RHEL), a bind-mounted project directory may be denied to the container. Relabel it on the host with `chcon -Rt container_file_t /path/to/project`, or add a custom SELinux policy. KBox does not pass `:z`/`:Z` because relabeling the user's working tree would be destructive.

When a kernel starts, KBox auto-detects the runtime (Docker first, then Podman). Force a specific engine with `--runtime docker` / `--runtime podman` or `KBOX_RUNTIME=...`. Note that forcing an engine disables the fallback to the other one, including when it was pinned at install time with `--runner`.

If no engine is found, set `DOCKER_HOST` or `CONTAINER_HOST` explicitly, e.g. on macOS: `DOCKER_HOST=unix://$HOME/.docker/run/docker.sock`.

SSH endpoints (`ssh://...`, commonly reported by `podman system connection list` for Podman machines) are not supported: point `CONTAINER_HOST` at a local socket, or use the CLI transport.

#### Podman on macOS

Podman on macOS runs containers inside a Linux VM. Docker Desktop keeps working because it shares most of the host filesystem and enables CPU emulation by default; a Podman machine is stricter, which explains failures that only happen with Podman.

- Start the machine before running a kernel: `podman machine start`.
- The API socket path changes every time the machine starts (it lives under `$TMPDIR`). KBox asks the Podman CLI for the current path, so you do not need to set `CONTAINER_HOST`. To set it yourself:
  ```bash
  export CONTAINER_HOST=unix://$(podman machine inspect --format '{{.ConnectionInfo.PodmanSocket.Path}}')
  ```
- The machine shares `$HOME` (and, depending on the version, `/Users`, `/private` and `/var/folders`) with the VM. Jupyter may put its connection file in a directory that is not shared. On macOS, KBox therefore copies the rewritten connection file to `~/Library/Caches/kbox/...` before starting a Podman container; the mount then always points at a path the VM can see.
- Your project directory must also be inside a shared path. Run `kbox doctor` to see the machine's mounts and whether the current directory is one of them. If it is not, the kernel cannot see your files, and you must recreate the machine with an extra volume (mounts cannot be added to an existing machine):
  ```bash
  podman machine stop && podman machine rm
  podman machine init --volume "$PWD:$PWD"
  podman machine start
  ```
- An image built for another CPU architecture (for example `linux/amd64` on Apple Silicon) needs Rosetta. Check with `kbox doctor <image>`; if Rosetta is disabled, recreate the machine with Rosetta enabled or use a `linux/arm64` image.
- Run `KBOX_RUNTIME=podman kbox doctor [image]` for a one-shot report of the selected runtime, API socket, Podman machine state/socket/Rosetta, image architecture and shared directories.

### 3. Installing a Containerized Kernel
You can create a new kernelspec using either a built-in kernel name or a path to an existing kernelspec directory.

#### Using Built-in Kernels
KBox comes with a set of predefined kernels (like `python3` and `bash`). You can list them using:
```bash
./kbox list
```

To install a built-in kernel:
```bash
./kbox install [--runner docker|podman] <image_name:tag> <built_in_name> [new_kernel_name]
```
**Example:**
```bash
./kbox install my-python-env:latest python3 kbox-py3.13
```

Pass `--runner` to pin the engine for that kernel. The choice is written as a `--runtime` flag in the generated `kernel.json` argv and as `KBOX_RUNTIME` in its `env` block (fallback), which is useful when both Docker and Podman are installed or when Jupyter does not inherit your shell environment:
```bash
./kbox install --runner podman my-python-env:latest python3 kbox-py3.13
```

When installing from an existing kernelspec directory, any environment variables defined in the original `kernel.json` are preserved in the newly created `kernel.json` and turned into `-e KEY` flags, so both the API and CLI transports forward their current values into the container. Variables whose names start with `KBOX_` are treated as KBox configuration and are not forwarded; `KBOX_CONTAINER_WORKDIR`, `KBOX_RUNTIME`, `KBOX_TRANSPORT` and `KBOX_KEEP_CONTAINER` are translated into their corresponding flags. If `--runner` is specified, it sets or overrides `KBOX_RUNTIME` in that environment and takes precedence in the generated flags.

> This will create a kernelspec that, when the kernel is started, will start the my-python-env:latest docker container. Inside this container, a ipython kernel will be started, with ZMQ ports forwarded outside of the container, towards the jupyter frontend that started the kernel.

#### Using a Custom Kernelspec Path
If you have a specific kernel configuration on your disk, you can point KBox to its directory:
```bash
./kbox install [--runner docker|podman] <image_name:tag> /path/to/kernelspec [new_kernel_name]
```

*Note: The Docker image must contain the necessary runtime and kernel package to support the kernel. See [python_dockerfile](./python_dockerfile/) and [ai_agent_dockerfile](./ai_agent_dockerfile/) for examples.*

`install` accepts the same container flags as `run` (`-v/--volume`, `-e/--env`, `-w/--workdir`, `--name`, `--rm/--no-rm`, `--runtime`, `--transport`) and bakes them into the generated `kernel.json` argv.

### 4. Direct `run` usage

`kbox run` mirrors the Docker/Podman CLI: options come before the two positional arguments, and everything after the delimiter is the kernel command. `kbox start` remains available as an alias for kernelspecs generated by earlier versions.

```bash
./kbox run [OPTIONS] <connection_file> <image> --argv <kernel command...>
```

| Option | Meaning |
| --- | --- |
| `-v`, `--volume <host:container[:opts]>` | Bind mount (repeatable). The host working directory is never mounted automatically. |
| `-e`, `--env <KEY[=VALUE]>` | Container variable (repeatable). A bare `KEY` takes the value from the `kbox run` environment; `KEY=VALUE` sets it directly. `KBOX_*` names are rejected because they configure KBox itself. |
| `-w`, `--workdir <path>` | Kernel process working directory inside the container (default `/kbox`). Use `-v` to mount files there. |
| `--name <name>` | Container name (default `kernel-<connection key>`). |
| `--rm`, `--no-rm` | Auto-remove the container on exit (default) or keep it for inspection. |
| `--runtime <docker\|podman\|auto>` | Container engine. |
| `--transport <auto\|api\|cli>` | How KBox reaches the engine. |
| `--argv`, `--cmd`, `--` | Separator before the kernel command. |

Example:

```bash
./kbox run -v "$PWD/data:/data:ro" -e API_KEY -w /workspace --runtime podman \
  ./kernel-connection.json my-python-env:latest \
  --argv python -m ipykernel_launcher -f /connection_file.json
```

The connection file is still mounted automatically at `/connection_file.json`; every other host directory must be supplied with `-v`. All flags take precedence over the `KBOX_*` environment variables described below; the variables remain as a fallback for kernelspecs generated by older KBox versions.

### 5. Verification
Verify that the new kernel is installed:
```bash
jupyter kernelspec list
```

You should now see your new kernel in the list:
```text
kbox-py3.13    /Users/mgg/Library/Jupyter/kernels/kbox-py3.13
```

## Usage

Once installed, simply select the `kbox-` kernel from your Jupyter dropdown. KBox will launch an instance of the specified Docker image and bridge the communication between the notebook and the container.

**Key Features:**
- **Working Directory**: The kernel process runs in the container directory set with `-w` (default `/kbox`). Mount your project or datasets explicitly with `-v` when installing the kernel.
- **Host Independence**: KBox manages the bridge between the host and the container, allowing you to use images that may have different OS requirements than your host.

### Container Working Directory
The kernel process runs from `/kbox` by default. Pass `-w /workspace` to `kbox run` to change that directory, or set `KBOX_CONTAINER_WORKDIR` as a fallback, for example in the generated `kernel.json`:

```json
"env": {
  "KBOX_CONTAINER_WORKDIR": "/workspace"
}
```

You can also add it to the original kernelspec's `env` before running `kbox install`; KBox then generates the `-w` flag and keeps the variable as a fallback. The path cannot be `/` or conflict with `/connection_file.json`. `-w` only selects the process directory: use `-v /host/path:/kbox` (or your chosen directory) to make host files available there.

### Kernel Network Exposure
On native Linux, KBox publishes the kernel's ZMQ ports on `127.0.0.1` only, so the kernel is not reachable from other machines. On macOS, Windows, and Docker Desktop (including Docker Desktop for Linux) the ports are published on `0.0.0.0`, because the Docker VM only forwards ports bound that way. Set `KBOX_PORT_BIND_HOST` to override the bind address, e.g. `KBOX_PORT_BIND_HOST=0.0.0.0` to reach a Linux kernel from another host.

### Non-root container users
KBox rewrites the Jupyter connection file with mode `0644` before mounting it as `/connection_file.json`, so images that run as a non-root user with a different UID (or through rootless Podman's UID mapping) can read it. The file stays in Jupyter's runtime directory, which is normally accessible only by your user.

### Quick Test
You can test the installation via the terminal:
```bash
jupyter console --kernel kbox-py3.13
```
