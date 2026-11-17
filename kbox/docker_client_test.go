package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/docker/docker/client"
	"github.com/docker/go-connections/nat"
)

func TestBuildPortBindings(t *testing.T) {
	t.Run("publishes all five channels", func(t *testing.T) {
		config := map[string]interface{}{
			"shell_port":   float64(50001),
			"iopub_port":   float64(50002),
			"stdin_port":   float64(50003),
			"hb_port":      float64(50004),
			"control_port": float64(50005),
		}

		binds, err := buildPortBindings(config, "127.0.0.1")
		if err != nil {
			t.Fatalf("buildPortBindings returned error: %v", err)
		}
		if len(binds) != 5 {
			t.Fatalf("expected 5 port bindings, got %d", len(binds))
		}

		for _, port := range []string{"50001", "50002", "50003", "50004", "50005"} {
			bind, ok := binds[nat.Port(port+"/tcp")]
			if !ok {
				t.Fatalf("missing binding for port %s", port)
			}
			if len(bind) != 1 || bind[0].HostIP != "127.0.0.1" || bind[0].HostPort != port {
				t.Fatalf("unexpected binding for port %s: %+v", port, bind)
			}
		}
	})

	t.Run("skips missing control port", func(t *testing.T) {
		config := map[string]interface{}{
			"shell_port": float64(50001),
			"iopub_port": float64(50002),
			"stdin_port": float64(50003),
			"hb_port":    float64(50004),
		}

		binds, err := buildPortBindings(config, "0.0.0.0")
		if err != nil {
			t.Fatalf("buildPortBindings returned error: %v", err)
		}
		if len(binds) != 4 {
			t.Fatalf("expected 4 port bindings, got %d", len(binds))
		}
		if binds[nat.Port("50001/tcp")][0].HostIP != "0.0.0.0" {
			t.Fatalf("expected host IP 0.0.0.0, got %q", binds[nat.Port("50001/tcp")][0].HostIP)
		}
	})

	t.Run("rejects missing mandatory port", func(t *testing.T) {
		config := map[string]interface{}{
			"shell_port": float64(50001),
			"iopub_port": float64(50002),
			"stdin_port": float64(50003),
		}

		if _, err := buildPortBindings(config, "127.0.0.1"); err == nil {
			t.Fatal("expected an error for the missing hb_port")
		}
	})

	t.Run("rejects invalid port", func(t *testing.T) {
		config := map[string]interface{}{
			"shell_port": "not-a-port",
			"iopub_port": float64(50002),
			"stdin_port": float64(50003),
			"hb_port":    float64(50004),
		}

		if _, err := buildPortBindings(config, "127.0.0.1"); err == nil {
			t.Fatal("expected an error for an invalid port")
		}
	})
}

func newTestAPIClient(t *testing.T, handler http.HandlerFunc) *KBoxClient {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	cli, err := client.NewClientWithOpts(
		client.WithHost("tcp://"+strings.TrimPrefix(srv.URL, "http://")),
		client.WithVersion("1.44"),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cli.Close() })

	return &KBoxClient{
		cli:     cli,
		ctx:     context.Background(),
		runtime: RuntimeInfo{Kind: RuntimePodman},
		staged:  make(map[string]string),
	}
}

func TestAPIConnectKBoxForwardsEnv(t *testing.T) {
	t.Setenv("KBOX_PORT_BIND_HOST", "127.0.0.1")
	t.Setenv(envForward, `["FOO"]`)
	t.Setenv("FOO", "bar")

	envCh := make(chan []string, 1)
	k := newTestAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/create"):
			var req struct {
				Env []string
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("cannot decode container config: %v", err)
			}
			envCh <- req.Env
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"Id":"abc123"}`)
		case strings.HasSuffix(r.URL.Path, "/containers/abc123/start"):
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/containers/abc123/json"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"State":{"Running":true,"ExitCode":0}}`)
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})

	if _, err := k.ConnectKBox(writeConnectionFile(t, t.TempDir()), "my-image:latest", []string{"python"}); err != nil {
		t.Fatalf("ConnectKBox returned error: %v", err)
	}
	containerEnv := <-envCh
	if len(containerEnv) != 1 || containerEnv[0] != "FOO=bar" {
		t.Fatalf("container did not receive the forwarded environment: %v", containerEnv)
	}
}

func TestAPIVerifyStartedRunning(t *testing.T) {
	k := newTestAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/containers/abc/json") {
			t.Errorf("unexpected request: %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"State":{"Running":true,"ExitCode":0}}`)
	})

	if err := k.verifyStarted("abc"); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestAPIVerifyStartedExited(t *testing.T) {
	k := newTestAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/containers/abc/json"):
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"State":{"Running":false,"ExitCode":7}}`)
		case strings.HasSuffix(r.URL.Path, "/containers/abc/logs"):
			fmt.Fprint(w, "kernel died: test failure\n")
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})

	err := k.verifyStarted("abc")
	if err == nil {
		t.Fatal("expected an error for a container that exited")
	}
	for _, want := range []string{"exited immediately", "exit code 7", "kernel died: test failure", envKeepContainer} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error should contain %q: %v", want, err)
		}
	}
}

func TestAPIVerifyStartedRemoved(t *testing.T) {
	k := newTestAPIClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"no such container: abc"}`)
	})

	err := k.verifyStarted("abc")
	if err == nil {
		t.Fatal("expected an error for a removed container")
	}
	if !strings.Contains(err.Error(), "exited immediately") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestPortBindHostEnvOverride(t *testing.T) {
	t.Setenv("KBOX_PORT_BIND_HOST", "192.0.2.10")

	// The override is returned before the client is consulted.
	client := &KBoxClient{}
	if got := client.portBindHost(); got != "192.0.2.10" {
		t.Fatalf("expected override 192.0.2.10, got %q", got)
	}
}
