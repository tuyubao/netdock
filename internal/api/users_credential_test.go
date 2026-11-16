package api

import (
	"regexp"
	"testing"

	"netdock/internal/core"
)

func TestGeneratedProxyCredentialUsesProtocolFormat(t *testing.T) {
	trojan, err := generatedProxyCredential(core.ProtocolTrojan)
	if err != nil {
		t.Fatalf("generate Trojan credential: %v", err)
	}
	if len(trojan) != 32 {
		t.Fatalf("Trojan credential length = %d, want 32", len(trojan))
	}

	vless, err := generatedProxyCredential(core.ProtocolVLESS)
	if err != nil {
		t.Fatalf("generate VLESS credential: %v", err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(vless) {
		t.Fatalf("VLESS credential %q is not an RFC 4122 v4 UUID", vless)
	}
}

func TestEnsureProxyCredentialPreservesExplicitAPIValue(t *testing.T) {
	req := createUserRequest{Protocol: "TROJAN", Secret: "existing-api-secret"}
	if err := ensureProxyCredential(&req); err != nil {
		t.Fatalf("ensure credential: %v", err)
	}
	if req.Secret != "existing-api-secret" {
		t.Fatalf("explicit API credential changed to %q", req.Secret)
	}
}
