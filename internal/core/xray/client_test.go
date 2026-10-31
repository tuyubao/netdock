package xray

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	"netdock/internal/core"
)

// newTestAdapter builds an adapter that talks to an in-process fake server.
//
// It goes through newAdapter instead of New so that the fake server can listen
// on an ephemeral port while New keeps enforcing the real 127.0.0.1:10085
// endpoint.
func newTestAdapter(t *testing.T, address string, mutate func(*Config)) *Adapter {
	t.Helper()

	cfg := Config{CallTimeout: 2 * time.Second}
	if mutate != nil {
		mutate(&cfg)
	}

	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatalf("dial %s: %v", address, err)
	}
	adapter := newAdapter(cfg, conn, address, SupportedCoreVersion)
	t.Cleanup(func() { _ = adapter.Close() })
	return adapter
}

func TestNewRejectsNonLoopbackAPIAddresses(t *testing.T) {
	for _, address := range []string{
		"10.0.0.1:10085",
		"0.0.0.0:10085",
		"example.com:10085",
		"[::1]:10085",
		"127.0.0.1",
	} {
		t.Run(address, func(t *testing.T) {
			if _, err := New(Config{APIAddress: address}); err == nil {
				t.Fatalf("New(%q) succeeded, want a rejection", address)
			}
		})
	}
}

func TestNewRejectsNonStandardPorts(t *testing.T) {
	for _, address := range []string{"127.0.0.1:10086", "127.0.0.1:0", "127.0.0.1:8080"} {
		if _, err := New(Config{APIAddress: address}); err == nil {
			t.Fatalf("New(%q) succeeded, want a rejection", address)
		}
	}
}

func TestNewAcceptsTheCanonicalAPIAddress(t *testing.T) {
	adapter, err := New(Config{APIAddress: DefaultAPIAddress, VersionProbe: staticProbe{version: SupportedCoreVersion}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })
}

func TestNewDefaultsToTheLoopbackAPIAddress(t *testing.T) {
	adapter, err := New(Config{VersionProbe: staticProbe{version: SupportedCoreVersion}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	identity, err := adapter.Identity(context.Background())
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if identity.APIAddress != DefaultAPIAddress {
		t.Fatalf("APIAddress = %q, want %q", identity.APIAddress, DefaultAPIAddress)
	}
	if identity.Kind != "xray" {
		t.Fatalf("Kind = %q, want %q", identity.Kind, "xray")
	}
}

func TestNewRejectsAnUnsupportedCoreVersion(t *testing.T) {
	_, err := New(Config{CoreVersion: "1.0.0"})
	if err == nil {
		t.Fatal("New with an unsupported core version succeeded, want a rejection")
	}
	if !errors.Is(err, core.ErrVersionMismatch) {
		t.Fatalf("error = %v, want %v", err, core.ErrVersionMismatch)
	}
}

func TestNewAcceptsThePinnedCoreVersion(t *testing.T) {
	adapter, err := New(Config{CoreVersion: SupportedCoreVersion, VersionProbe: staticProbe{version: SupportedCoreVersion}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	identity, err := adapter.Identity(context.Background())
	if err != nil {
		t.Fatalf("Identity: %v", err)
	}
	if identity.Version != SupportedCoreVersion {
		t.Fatalf("Version = %q, want %q", identity.Version, SupportedCoreVersion)
	}
}

func TestCapabilitiesDeclareDynamicUserSupport(t *testing.T) {
	adapter, err := New(Config{VersionProbe: staticProbe{version: SupportedCoreVersion}})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = adapter.Close() })

	capabilities := adapter.Capabilities(context.Background())
	for _, protocol := range []core.Protocol{core.ProtocolTrojan, core.ProtocolVLESS} {
		capability, ok := capabilities.DynamicUsers[protocol]
		if !ok {
			t.Fatalf("no capability declared for %s", protocol)
		}
		if !capability.Supported {
			t.Fatalf("%s: dynamic users are not supported", protocol)
		}
		if !capability.PreservesExistingStreams {
			t.Fatalf("%s: the capability does not preserve existing streams", protocol)
		}
		if capability.Persistence != core.MutationPersistenceExternalCheckpoint {
			t.Fatalf("%s: persistence = %q, want %q", protocol, capability.Persistence, core.MutationPersistenceExternalCheckpoint)
		}
	}
	if !capabilities.UserTraffic.Supported {
		t.Fatal("user traffic is not supported")
	}
	if capabilities.FullConfigApply.Supported {
		t.Fatal("full config apply must not be claimed before the renderer exists")
	}
}

// captureHandler records every log record so that a test can assert that no
// credential ever reaches the log.
type captureHandler struct {
	records []slog.Record
}

func (h *captureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *captureHandler) Handle(_ context.Context, record slog.Record) error {
	h.records = append(h.records, record)
	return nil
}

func (h *captureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *captureHandler) WithGroup(string) slog.Handler { return h }

func (h *captureHandler) text() string {
	var b strings.Builder
	for _, record := range h.records {
		b.WriteString(record.Message)
		b.WriteString(" ")
		record.Attrs(func(attr slog.Attr) bool {
			b.WriteString(attr.Value.String())
			b.WriteString(" ")
			return true
		})
		b.WriteString("\n")
	}
	return b.String()
}

func TestAdapterNeverLogsCredentials(t *testing.T) {
	fake := newFakeXray()
	address, _ := startFakeXray(t, fake)

	handler := &captureHandler{}
	adapter := newTestAdapter(t, address, func(cfg *Config) {
		cfg.Logger = slog.New(handler)
	})

	const password = "correct-horse-battery-staple"
	err := adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Level:      1,
		Credential: core.CredentialMaterial{
			Protocol: core.ProtocolTrojan,
			Secret:   password,
		},
	})
	if err != nil {
		t.Fatalf("AddRuntimeUser: %v", err)
	}

	// Guard against a vacuous assertion: the adapter has to log the
	// operation, or there would be nothing for the credential check to
	// inspect.
	if len(handler.records) == 0 {
		t.Fatal("the adapter logged nothing")
	}
	if logged := handler.text(); strings.Contains(logged, password) {
		t.Fatalf("the credential leaked into the log:\n%s", logged)
	}
}

func TestAdapterLogsTheErrorClassWithoutTheCoreMessage(t *testing.T) {
	fake := newFakeXray()
	fake.alterErr = status.Error(codes.Unknown, "failed to parse user: secret-material")
	address, _ := startFakeXray(t, fake)

	handler := &captureHandler{}
	adapter := newTestAdapter(t, address, func(cfg *Config) {
		cfg.Logger = slog.New(handler)
	})

	_ = adapter.AddRuntimeUser(context.Background(), "inbound-1", core.RuntimeUser{
		RuntimeKey: "user@example.com",
		Protocol:   core.ProtocolTrojan,
		Credential: core.CredentialMaterial{Protocol: core.ProtocolTrojan, Secret: "secret-material"},
	})

	logged := handler.text()
	if !strings.Contains(logged, "AddRuntimeUser") {
		t.Fatalf("the log does not name the operation:\n%s", logged)
	}
	if strings.Contains(logged, "secret-material") {
		t.Fatalf("the core message leaked into the log:\n%s", logged)
	}
}
