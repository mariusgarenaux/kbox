package main

import (
	"errors"
	"strings"
	"testing"
)

func TestParseTransport(t *testing.T) {
	cases := []struct {
		value string
		want  TransportKind
	}{
		{"", TransportAuto},
		{"auto", TransportAuto},
		{"API", TransportAPI},
		{" cli ", TransportCLI},
	}

	for _, tc := range cases {
		t.Setenv(envTransport, tc.value)
		got, err := parseTransport()
		if err != nil {
			t.Fatalf("parseTransport(%q) returned error: %v", tc.value, err)
		}
		if got != tc.want {
			t.Fatalf("parseTransport(%q) = %q, want %q", tc.value, got, tc.want)
		}
	}

	t.Setenv(envTransport, "ssh")
	if _, err := parseTransport(); err == nil || !strings.Contains(err.Error(), "invalid KBOX_TRANSPORT") {
		t.Fatalf("expected an invalid transport error, got %v", err)
	}
}

func TestSelectKernelClient(t *testing.T) {
	apiErr := errors.New("no API endpoint")
	cliErr := errors.New("no podman CLI")

	fakeAPI := func() (*KBoxClient, RuntimeInfo, error) {
		return &KBoxClient{runtime: RuntimeInfo{Kind: RuntimePodman, Transport: TransportAPI}}, RuntimeInfo{
			Kind:   RuntimePodman,
			Source: "auto-detected socket",
		}, nil
	}
	fakeCLI := func() (*CLIClient, error) {
		return &CLIClient{runtime: RuntimeInfo{Kind: RuntimePodman, Transport: TransportCLI}}, nil
	}

	t.Run("uses the API when it answers", func(t *testing.T) {
		client, err := selectKernelClient(TransportAuto, RuntimeAuto, fakeAPI, func() (*CLIClient, error) {
			t.Fatal("CLI must not be used when the API answers")
			return nil, nil
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if client.Runtime().Transport != TransportAPI {
			t.Fatalf("expected API transport, got %+v", client.Runtime())
		}
	})

	t.Run("falls back to the podman CLI", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{}, apiErr
		}
		client, err := selectKernelClient(TransportAuto, RuntimeAuto, connect, fakeCLI)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if client.Runtime().Transport != TransportCLI {
			t.Fatalf("expected CLI transport, got %+v", client.Runtime())
		}
	})

	t.Run("api transport never falls back", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{}, apiErr
		}
		_, err := selectKernelClient(TransportAPI, RuntimeAuto, connect, fakeCLI)
		if !errors.Is(err, apiErr) {
			t.Fatalf("expected the API error, got %v", err)
		}
	})

	t.Run("explicit endpoints do not fall back", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{Source: envContainerHost}, apiErr
		}
		_, err := selectKernelClient(TransportAuto, RuntimePodman, connect, func() (*CLIClient, error) {
			t.Fatal("CLI must not be used for an explicit endpoint")
			return nil, nil
		})
		if !errors.Is(err, apiErr) {
			t.Fatalf("expected the API error, got %v", err)
		}
	})

	t.Run("docker does not use the podman CLI", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{Kind: RuntimeDocker}, apiErr
		}
		_, err := selectKernelClient(TransportAuto, RuntimeDocker, connect, func() (*CLIClient, error) {
			t.Fatal("CLI must not be used for Docker")
			return nil, nil
		})
		if !errors.Is(err, apiErr) {
			t.Fatalf("expected the API error, got %v", err)
		}
	})

	t.Run("auto-detected docker does not use the podman CLI", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{Kind: RuntimeDocker, Source: "auto-detected socket"}, apiErr
		}
		_, err := selectKernelClient(TransportAuto, RuntimeAuto, connect, func() (*CLIClient, error) {
			t.Fatal("CLI must not be used for an auto-detected Docker engine")
			return nil, nil
		})
		if !errors.Is(err, apiErr) {
			t.Fatalf("expected the API error, got %v", err)
		}
	})

	t.Run("reports both failures", func(t *testing.T) {
		connect := func() (*KBoxClient, RuntimeInfo, error) {
			return nil, RuntimeInfo{}, apiErr
		}
		_, err := selectKernelClient(TransportAuto, RuntimeAuto, connect, func() (*CLIClient, error) {
			return nil, cliErr
		})
		if err == nil {
			t.Fatal("expected an error")
		}
		for _, want := range []string{apiErr.Error(), cliErr.Error()} {
			if !strings.Contains(err.Error(), want) {
				t.Fatalf("error should contain %q: %v", want, err)
			}
		}
	})
}
