package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

var (
	version = "dev"
)

func printUsage() {
	fmt.Println("KBox - Jupyter Kernel Container Management CLI")
	fmt.Println("\nUsage:")
	fmt.Println("  kbox <command> [arguments]")
	fmt.Println("\nCommands:")
	fmt.Println("  run     - Setup and start a kernel container (alias: start)")
	fmt.Println("  install - Create a Jupyter kernelspec for a Docker or Podman image from a built-in name or kernelspec directory")
	fmt.Println("  list    - List all built-in kernels available for installation")
	fmt.Println("  doctor  - Diagnose the container runtime, Podman machine and mounts")
	fmt.Println("\nExample:")
	fmt.Println("  kbox run -v /data:/data -e FOO=bar ./kernel-connection.json my-image:latest --argv python -m ipykernel_launcher -f /connection_file.json")
	fmt.Println("  Run `kbox run --help` for all run options.")
	fmt.Println("  kbox install [run flags] my-image:latest python3 [new_kernel_name]")
	fmt.Println("  kbox install [run flags] my-image:latest /path/to/kernelspec [new_kernel_name]")
	fmt.Println("  Run `kbox install --help` for all install options.")
	fmt.Println("  kbox list")
	fmt.Println("\nEnvironment (fallback when a flag is not given):")
	fmt.Println("  DOCKER_HOST / CONTAINER_HOST  Container runtime endpoint")
	fmt.Println("  KBOX_RUNTIME                  docker, podman or auto (default: auto)")
	fmt.Println("  KBOX_TRANSPORT                auto, api or cli (default: auto)")
	fmt.Println("  KBOX_PODMAN_BIN / KBOX_DOCKER_BIN  CLI executable override")
	fmt.Println("  KBOX_KEEP_CONTAINER           Keep a failed CLI container for inspection")
	fmt.Println("  KBOX_PORT_BIND_HOST           Host IP used to publish kernel ports")
	fmt.Println("  KBOX_CONTAINER_WORKDIR        Kernel process directory in the container (default: /kbox)")
}

func printRunUsage() {
	fmt.Println("Usage:")
	fmt.Println("  kbox run [OPTIONS] <connection_file> <image> --argv <kernel command...>")
	fmt.Println("  (`kbox start` is kept as an alias for existing kernelspecs.)")
	fmt.Println("\nOptions (flags take precedence over the KBOX_* environment fallback):")
	fmt.Println("  -v, --volume <host:container[:opts]>   Bind mount (repeatable)")
	fmt.Println("  -e, --env <KEY[=VALUE]>                Container environment (repeatable)")
	fmt.Println("  -w, --workdir <path>                   Container working directory")
	fmt.Println("      --name <name>                      Container name")
	fmt.Println("      --rm / --no-rm                     Auto-remove the container (default: --rm)")
	fmt.Println("      --runtime <docker|podman|auto>      Container engine")
	fmt.Println("      --transport <auto|api|cli>          How to reach the engine")
	fmt.Println("      --argv, --cmd, --                  Everything after this is the kernel command")
	fmt.Println("  -h, --help                             Show this help")
	fmt.Println("\nExample:")
	fmt.Println("  kbox run -v /data:/data:ro -e API_KEY ./kernel-connection.json my-image:latest --argv python -m ipykernel_launcher -f /connection_file.json")
}

func printInstallUsage() {
	fmt.Println("Usage:")
	fmt.Println("  kbox install [OPTIONS] <image> <built_in_name|kernelspec_dir> [new_kernel_name]")
	fmt.Println("\nOptions (forwarded into the generated kernel.json argv):")
	fmt.Println("  -v, --volume <host:container[:opts]>   Bind mount (repeatable)")
	fmt.Println("  -e, --env <KEY[=VALUE]>                Container environment (repeatable)")
	fmt.Println("  -w, --workdir <path>                   Container working directory")
	fmt.Println("      --name <name>                      Container name")
	fmt.Println("      --rm / --no-rm                     Auto-remove the container")
	fmt.Println("      --runner, --runtime <docker|podman|auto>  Container engine")
	fmt.Println("      --transport <auto|api|cli>          How to reach the engine")
	fmt.Println("  -h, --help                             Show this help")
	fmt.Println("\nExample:")
	fmt.Println("  kbox install -v /data:/data:ro -e API_KEY --runtime podman my-image:latest python3 kbox-python3")
}

type BuiltInKernel struct {
	DisplayName string   `json:"display_name"`
	Language    string   `json:"language"`
	Argv        []string `json:"argv"`
}

var knownKernels = map[string]BuiltInKernel{
	"python3": {
		DisplayName: "Python 3",
		Language:    "python",
		Argv:        []string{"python", "-m", "ipykernel_launcher", "-f", "{connection_file}"},
	},
	"python": {
		DisplayName: "Python 3",
		Language:    "python",
		Argv:        []string{"python", "-m", "ipykernel_launcher", "-f", "{connection_file}"},
	},
	"bash": {
		DisplayName: "Bash",
		Language:    "bash",
		Argv:        []string{"python", "-m", "bash_kernel", "-f", "{connection_file}"},
	},
	"pydantic_ai": {
		DisplayName: "Pydantic AI Agent",
		Language:    "text",
		Argv:        []string{"python", "-m", "pydantic_ai_kernel", "-f", "{connection_file}"},
	},
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]

	if cmd == "run" || cmd == "start" {
		opts, err := parseStartArgs(os.Args[2:])
		if err == errHelpRequested {
			printRunUsage()
			return
		}
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			printRunUsage()
			os.Exit(1)
		}

		client, err := NewKernelClientWith(clientOptions{
			Runtime:   opts.Runtime,
			Transport: opts.Transport,
		})
		if err != nil {
			fmt.Printf("Error connecting to container runtime: %v\n", err)
			os.Exit(1)
		}
		runtimeInfo := client.Runtime()

		containerID, err := client.ConnectKBoxWith(opts.startRequest)
		if err != nil {
			fmt.Printf("Error during connection setup: %v\n", err)
			os.Exit(1)
		}
		for _, mount := range client.DirectoryMounts() {
			fmt.Printf("Directory %s is forwarded to %s in the container.\n", mount.Host, mount.Container)
		}
		fmt.Printf("Container %s started (%s via %s). Waiting for shutdown signal...\n", containerID, runtimeInfo.Kind, runtimeInfo.Transport)

		sigChan := make(chan os.Signal, 1)
		signal.Notify(sigChan, syscall.SIGINT, syscall.SIGTERM)
		<-sigChan

		fmt.Printf("\nShutdown signal received. Stopping container %s...\n", containerID)
		if err := client.StopContainer(containerID); err != nil {
			fmt.Printf("Error stopping container: %v\n", err)
		} else {
			fmt.Println("Container stopped successfully.")
		}
	} else if cmd == "install" {
		opts, err := parseInstallArgs(os.Args[2:])
		if err == errHelpRequested {
			printInstallUsage()
			return
		}
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			printInstallUsage()
			os.Exit(1)
		}
		tag := opts.Tag
		kernelInput := opts.KernelInput

		var sourceKernelspec map[string]interface{}
		var kernelName string

		// Check if the input is a known built-in kernel
		if builtIn, ok := knownKernels[kernelInput]; ok {
			kernelName = kernelInput
			sourceKernelspec = map[string]interface{}{
				"display_name": builtIn.DisplayName,
				"language":     builtIn.Language,
				"argv":         builtIn.Argv,
			}
		} else {
			// If not a built-in name, it must be a path
			if !filepath.IsAbs(kernelInput) && !strings.Contains(kernelInput, "/") {
				fmt.Println("Error: 'install' requires a known built-in kernel name or a path to a kernelspec directory")
				printInstallUsage()
				os.Exit(1)
			}

			// Verify the path exists and is a directory
			if info, err := os.Stat(kernelInput); err == nil && info.IsDir() {
				kernelName = filepath.Base(kernelInput)
				kernelJsonPath := filepath.Join(kernelInput, "kernel.json")
				if data, err := os.ReadFile(kernelJsonPath); err == nil {
					json.Unmarshal(data, &sourceKernelspec)
				}
			} else {
				fmt.Printf("Error: path %s is not a directory or does not exist\n", kernelInput)
				os.Exit(1)
			}
		}

		// Determine base kernels directory based on OS for the destination
		baseKernelsDir := filepath.Join(os.Getenv("HOME"), ".local", "share", "jupyter", "kernels")
		if runtime.GOOS == "darwin" {
			baseKernelsDir = filepath.Join(os.Getenv("HOME"), "Library", "Jupyter", "kernels")
		}

		// Create a unique name for the kbox wrapped kernel to avoid overwriting the source
		kboxKernelName := "kbox-" + kernelName
		if opts.KernelName != "" {
			kboxKernelName = opts.KernelName
		}

		execPath, err := os.Executable()
		if err != nil {
			fmt.Printf("Error getting executable path: %v\n", err)
			os.Exit(1)
		}

		// Default kernel command if no source kernel was found.
		kernelCmd := []string{"python", "-m", "ipykernel_launcher", "-f", "/connection_file.json"}
		displayName := fmt.Sprintf("KBox - %s", kernelName)
		language := "python"

		if sourceKernelspec != nil {
			if srcArgv, ok := stringSlice(sourceKernelspec["argv"]); ok && len(srcArgv) > 0 {
				kernelCmd = srcArgv
			}
			if dn, ok := sourceKernelspec["display_name"].(string); ok {
				displayName = fmt.Sprintf("KBox - %s", dn)
			}
			if lang, ok := sourceKernelspec["language"].(string); ok {
				language = lang
			}
		}

		flags, err := installStartFlags(opts, sourceKernelEnv(sourceKernelspec))
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}
		argv := wrapperArgv(execPath, tag, flags, kernelCmd)

		newKernelspec := map[string]interface{}{
			"argv":         argv,
			"display_name": displayName,
			"language":     language,
		}

		env := kernelSpecEnv(sourceKernelspec, opts.Runner)
		if len(env) > 0 {
			newKernelspec["env"] = env
		}

		kernelspecData, err := json.MarshalIndent(newKernelspec, "", "  ")
		if err != nil {
			fmt.Printf("Error marshaling kernelspec: %v\n", err)
			os.Exit(1)
		}

		kernelspecDir := filepath.Join(baseKernelsDir, kboxKernelName)
		if err := os.MkdirAll(kernelspecDir, 0755); err != nil {
			fmt.Printf("Error creating kernelspec directory: %v\n", err)
			os.Exit(1)
		}

		if err := os.WriteFile(filepath.Join(kernelspecDir, "kernel.json"), kernelspecData, 0644); err != nil {
			fmt.Printf("Error writing kernel.json: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Jupyter Kernelspec created for '%s' at %s\n", kboxKernelName, kernelspecDir)
	} else if cmd == "list" {
		fmt.Println("Available built-in kernels:")
		for name, kernel := range knownKernels {
			fmt.Printf("  - %s (%s): %s\n    Argv: %v\n", name, kernel.Language, kernel.DisplayName, kernel.Argv)
		}
	} else if cmd == "doctor" {
		doctorReport(os.Args[2:])
	} else {
		printUsage()
	}

}
