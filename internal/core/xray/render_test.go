package xray_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"netdock/internal/core"
	"netdock/internal/core/xray"
)

// testTLS is a valid TLS block for the renderer tests. The paths are
// placeholders: rendering never opens a certificate file.
func testTLS() core.TLSConfig {
	return core.TLSConfig{
		Enabled:         true,
		ServerName:      "example.com",
		CertificatePath: "/etc/netdock/tls/cert.pem",
		KeyPath:         "/etc/netdock/tls/key.pem",
		ALPN:            []string{"h2", "http/1.1"},
	}
}

// testDesired builds the canonical two-inbound configuration used by the
// determinism and golden tests. The user order is deliberately unsorted.
func testDesired() core.DesiredConfig {
	return core.DesiredConfig{
		Revision: "rev-0001",
		Inbounds: []core.DesiredInbound{
			{
				Tag:           "vless-tls",
				Protocol:      core.ProtocolVLESS,
				ListenAddress: "0.0.0.0",
				Port:          9443,
				Enabled:       true,
				TLS:           testTLS(),
				Users: []core.DesiredUser{
					{
						RuntimeKey: "nd:vless-1",
						Level:      2,
						Enabled:    true,
						Credential: core.CredentialMaterial{
							Protocol:   core.ProtocolVLESS,
							Secret:     "golden-vless-uuid-1",
							Flow:       "xtls-rprx-vision",
							Encryption: "none",
						},
					},
				},
			},
			{
				Tag:           "trojan-tls",
				Protocol:      core.ProtocolTrojan,
				ListenAddress: "0.0.0.0",
				Port:          8443,
				Enabled:       true,
				TLS:           testTLS(),
				Users: []core.DesiredUser{
					{
						RuntimeKey: "nd:trojan-b",
						Level:      0,
						Enabled:    true,
						Credential: core.CredentialMaterial{
							Protocol: core.ProtocolTrojan,
							Secret:   "golden-trojan-password-b",
						},
					},
					{
						RuntimeKey: "nd:trojan-a",
						Level:      1,
						Enabled:    true,
						Credential: core.CredentialMaterial{
							Protocol: core.ProtocolTrojan,
							Secret:   "golden-trojan-password-a",
						},
					},
				},
			},
		},
	}
}

func TestRenderProducesByteIdenticalOutputForTheSameInput(t *testing.T) {
	renderer := xray.NewRenderer()

	first, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("first Render: %v", err)
	}
	second, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("second Render: %v", err)
	}

	if !bytes.Equal(first.Content, second.Content) {
		t.Fatal("identical input rendered different bytes")
	}
	if first.Digest != second.Digest {
		t.Fatalf("identical input rendered digests %q and %q", first.Digest, second.Digest)
	}
	if first.Revision != "rev-0001" {
		t.Fatalf("Revision = %q, want rev-0001", first.Revision)
	}
}

func TestRenderIsIndependentOfInputOrder(t *testing.T) {
	renderer := xray.NewRenderer()

	base, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	shuffled := testDesired()
	shuffled.Inbounds[0], shuffled.Inbounds[1] = shuffled.Inbounds[1], shuffled.Inbounds[0]
	users := shuffled.Inbounds[0].Users
	users[0], users[1] = users[1], users[0]

	other, err := renderer.Render(shuffled)
	if err != nil {
		t.Fatalf("Render shuffled: %v", err)
	}
	if !bytes.Equal(base.Content, other.Content) {
		t.Fatal("the rendered bytes depend on the input order")
	}
}

func TestRenderMatchesTheGoldenFile(t *testing.T) {
	renderer := xray.NewRenderer()

	rendered, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	golden, err := os.ReadFile(filepath.Join("testdata", "trojan_vless_tls.golden.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	if !bytes.Equal(rendered.Content, golden) {
		t.Fatalf("rendered output differs from the golden file:\n--- rendered ---\n%s\n--- golden ---\n%s",
			rendered.Content, golden)
	}
}

// writeTestCertificate generates a throwaway self-signed certificate. The
// real pinned binary opens and parses the certificate files during
// `run -test`, so the placeholder paths of the fixtures must be replaced
// with real material when the binary is present.
func writeTestCertificate(t *testing.T) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:     []string{"example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyBytes, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write certificate: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyBytes}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	return certPath, keyPath
}

// TestGoldenConfigurationPassesThePinnedXrayValidation runs the real pinned
// binary against the golden file when NETDOCK_XRAY_BINARY points at it. The
// golden bytes stay canonical: only the placeholder certificate paths are
// replaced with throwaway certificates, because `run -test` parses them.
// The development VM has no Xray binary, so it skips there; the fixed argv
// and the report handling are covered by the injected-runner tests.
func TestGoldenConfigurationPassesThePinnedXrayValidation(t *testing.T) {
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" {
		t.Skip("NETDOCK_XRAY_BINARY is not set")
	}

	golden, err := os.ReadFile(filepath.Join("testdata", "trojan_vless_tls.golden.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	certPath, keyPath := writeTestCertificate(t)
	content := bytes.ReplaceAll(golden, []byte("/etc/netdock/tls/cert.pem"), []byte(certPath))
	content = bytes.ReplaceAll(content, []byte("/etc/netdock/tls/key.pem"), []byte(keyPath))
	candidate := filepath.Join(t.TempDir(), "golden.json")
	if err := os.WriteFile(candidate, content, 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	report, err := validator.Validate(context.Background(), candidate, nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid {
		t.Fatalf("xray rejected the golden configuration: %v", report.Errors)
	}
}

// TestRenderedConfigurationPassesThePinnedXrayValidation runs the pinned
// binary against the live output of the renderer: the two-inbound Trojan+TLS
// and VLESS+TLS configuration with a disabled user removed. It closes the
// loop render -> validate on the actual bytes, not just the golden copy.
func TestRenderedConfigurationPassesThePinnedXrayValidation(t *testing.T) {
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" {
		t.Skip("NETDOCK_XRAY_BINARY is not set")
	}

	certPath, keyPath := writeTestCertificate(t)
	desired := testDesired()
	desired.Inbounds[1].Users[0].Enabled = false // nd:trojan-b drops out
	for i := range desired.Inbounds {
		desired.Inbounds[i].TLS.CertificatePath = certPath
		desired.Inbounds[i].TLS.KeyPath = keyPath
	}
	rendered, err := xray.NewRenderer().Render(desired)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	candidate := filepath.Join(t.TempDir(), "rendered.json")
	if err := os.WriteFile(candidate, rendered.Content, 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	report, err := validator.Validate(context.Background(), candidate, nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid {
		t.Fatalf("xray rejected the rendered configuration: %v", report.Errors)
	}
}

func TestRenderDigestIsTheSHA256OfTheContent(t *testing.T) {
	renderer := xray.NewRenderer()

	rendered, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	sum := sha256.Sum256(rendered.Content)
	if rendered.Digest != hex.EncodeToString(sum[:]) {
		t.Fatalf("Digest = %q, want the sha256 of the content", rendered.Digest)
	}
}

func TestRenderSkipsDisabledUsersAndInbounds(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].Enabled = false // vless-tls
	desired.Inbounds[1].Users[0].Enabled = false

	rendered, err := renderer.Render(desired)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	content := string(rendered.Content)
	if strings.Contains(content, "vless-tls") {
		t.Fatal("a disabled inbound was rendered")
	}
	if strings.Contains(content, "nd:trojan-b") {
		t.Fatal("a disabled user was rendered")
	}
	if !strings.Contains(content, "nd:trojan-a") {
		t.Fatal("an enabled user was not rendered")
	}
}

func TestRenderRejectsDuplicateTags(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[1].Tag = desired.Inbounds[0].Tag

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsDuplicateRuntimeKeys(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].Users[0].RuntimeKey = desired.Inbounds[1].Users[0].RuntimeKey

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsDuplicateListenAddressesAndPorts(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].ListenAddress = desired.Inbounds[1].ListenAddress
	desired.Inbounds[0].Port = desired.Inbounds[1].Port

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsTheReservedAPITag(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].Tag = "api"

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsAnUnsupportedProtocol(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].Protocol = core.ProtocolUnknown

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsAProtocolCredentialMismatch(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[1].Users[0].Credential.Protocol = core.ProtocolVLESS

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsTLSInboundsWithoutCertificateFiles(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].TLS.CertificatePath = ""

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsInboundsWithoutTLS(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[0].TLS.Enabled = false

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsEmptyCredentials(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[1].Users[0].Credential.Secret = ""

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

func TestRenderRejectsAnEmptyInboundList(t *testing.T) {
	renderer := xray.NewRenderer()

	_, err := renderer.Render(core.DesiredConfig{Revision: "rev-empty"})
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

// Every error message is safe to persist, log, and return over the API.
func TestRenderErrorsNeverContainCredentials(t *testing.T) {
	renderer := xray.NewRenderer()

	cases := []struct {
		name   string
		mutate func(*core.DesiredConfig)
	}{
		{"duplicate tag", func(d *core.DesiredConfig) { d.Inbounds[1].Tag = d.Inbounds[0].Tag }},
		{"duplicate key", func(d *core.DesiredConfig) { d.Inbounds[0].Users[0].RuntimeKey = d.Inbounds[1].Users[0].RuntimeKey }},
		{"duplicate port", func(d *core.DesiredConfig) {
			d.Inbounds[0].ListenAddress = d.Inbounds[1].ListenAddress
			d.Inbounds[0].Port = d.Inbounds[1].Port
		}},
		{"protocol mismatch", func(d *core.DesiredConfig) {
			d.Inbounds[1].Users[0].Credential.Protocol = core.ProtocolVLESS
		}},
		{"missing certificate", func(d *core.DesiredConfig) { d.Inbounds[0].TLS.CertificatePath = "" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			desired := testDesired()
			tc.mutate(&desired)

			_, err := renderer.Render(desired)
			if err == nil {
				t.Fatal("Render succeeded, want an error")
			}
			message := err.Error()
			for _, secret := range []string{
				"golden-trojan-password-a",
				"golden-trojan-password-b",
				"golden-vless-uuid-1",
			} {
				if strings.Contains(message, secret) {
					t.Fatalf("error %q leaks the credential %q", message, secret)
				}
			}
		})
	}
}

func TestRenderSpecialCharactersRoundTrip(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[1].Tag = `trojan "special" \ tag`
	desired.Inbounds[1].Users[0].RuntimeKey = "nd:用户-1"

	rendered, err := renderer.Render(desired)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	var parsed struct {
		Inbounds []struct {
			Tag      string `json:"tag"`
			Settings struct {
				Clients []struct {
					Email string `json:"email"`
				} `json:"clients"`
			} `json:"settings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(rendered.Content, &parsed); err != nil {
		t.Fatalf("the rendered content is not valid JSON: %v", err)
	}
	foundTag, foundKey := false, false
	for _, inbound := range parsed.Inbounds {
		if inbound.Tag == desired.Inbounds[1].Tag {
			foundTag = true
		}
		for _, client := range inbound.Settings.Clients {
			if client.Email == "nd:用户-1" {
				foundKey = true
			}
		}
	}
	if !foundTag || !foundKey {
		t.Fatalf("special characters did not survive the JSON round trip (tag %v, key %v)", foundTag, foundKey)
	}
}

func TestRenderIncludesTheFixedAPIStatsAndPolicy(t *testing.T) {
	renderer := xray.NewRenderer()

	rendered, err := renderer.Render(testDesired())
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	var parsed struct {
		API struct {
			Tag      string   `json:"tag"`
			Services []string `json:"services"`
		} `json:"api"`
		Stats  map[string]any `json:"stats"`
		Policy struct {
			Levels map[string]struct {
				StatsUserUplink   bool `json:"statsUserUplink"`
				StatsUserDownlink bool `json:"statsUserDownlink"`
			} `json:"levels"`
		} `json:"policy"`
		Inbounds []struct {
			Tag      string `json:"tag"`
			Listen   string `json:"listen"`
			Port     uint32 `json:"port"`
			Protocol string `json:"protocol"`
		} `json:"inbounds"`
		Outbounds []struct {
			Protocol string `json:"protocol"`
		} `json:"outbounds"`
		Routing struct {
			Rules []struct {
				InboundTag  []string `json:"inboundTag"`
				OutboundTag string   `json:"outboundTag"`
			} `json:"rules"`
		} `json:"routing"`
	}
	if err := json.Unmarshal(rendered.Content, &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if parsed.API.Tag != "api" {
		t.Fatalf("api.tag = %q, want api", parsed.API.Tag)
	}
	if len(parsed.API.Services) != 2 || parsed.API.Services[0] != "HandlerService" || parsed.API.Services[1] != "StatsService" {
		t.Fatalf("api.services = %v, want [HandlerService StatsService]", parsed.API.Services)
	}
	if parsed.Stats == nil {
		t.Fatal("the stats block is missing")
	}
	for _, level := range []string{"0", "1", "2"} {
		policy, ok := parsed.Policy.Levels[level]
		if !ok {
			t.Fatalf("policy level %q is missing", level)
		}
		if !policy.StatsUserUplink || !policy.StatsUserDownlink {
			t.Fatalf("policy level %q does not enable user counters", level)
		}
	}

	apiInbound := parsed.Inbounds[0]
	if apiInbound.Tag != "api" || apiInbound.Listen != "127.0.0.1" || apiInbound.Port != 10085 || apiInbound.Protocol != "dokodemo-door" {
		t.Fatalf("the first inbound is not the fixed API listener: %+v", apiInbound)
	}
	if len(parsed.Outbounds) != 1 || parsed.Outbounds[0].Protocol != "freedom" {
		t.Fatalf("outbounds = %+v, want one freedom outbound", parsed.Outbounds)
	}
	if len(parsed.Routing.Rules) != 1 ||
		len(parsed.Routing.Rules[0].InboundTag) != 1 ||
		parsed.Routing.Rules[0].InboundTag[0] != "api" ||
		parsed.Routing.Rules[0].OutboundTag != "api" {
		t.Fatalf("routing rules = %+v, want the api rule", parsed.Routing.Rules)
	}
}

func TestRenderRejectsAnUnknownProtocolFromTheDesiredConfig(t *testing.T) {
	renderer := xray.NewRenderer()

	desired := testDesired()
	desired.Inbounds[1].Protocol = core.Protocol("SHADOWSOCKS")

	_, err := renderer.Render(desired)
	if !errorsIsInvalidArgument(err) {
		t.Fatalf("Render error = %v, want an invalid-argument class", err)
	}
}

// --- Command validation ---

// fakeRunner records the argv the validator used and returns a canned result.
type fakeRunner struct {
	output []byte
	err    error
	block  bool

	name string
	args []string
}

func (r *fakeRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	r.name = name
	r.args = args
	if r.block {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return r.output, r.err
}

// writeFakeBinary creates a file that stands in for the pinned xray binary.
// It is never executed: the validator gets a fake runner.
func writeFakeBinary(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "xray")
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake binary: %v", err)
	}
	return path
}

func writeTLSCandidate(t *testing.T, certPath, keyPath string) string {
	t.Helper()
	content := []byte(`{"inbounds":[{"streamSettings":{"security":"tls","tlsSettings":{"certificates":[{"certificateFile":` +
		strconv.Quote(certPath) + `,"keyFile":` + strconv.Quote(keyPath) + `}]}}}]}`)
	path := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}
	return path
}

func TestCommandValidatorRejectsInvalidAndMismatchedTLSMaterialBeforeXray(t *testing.T) {
	tests := []struct {
		name     string
		material func(t *testing.T) (string, string)
	}{
		{
			name: "invalid PEM",
			material: func(t *testing.T) (string, string) {
				dir := t.TempDir()
				certPath := filepath.Join(dir, "cert.pem")
				keyPath := filepath.Join(dir, "key.pem")
				if err := os.WriteFile(certPath, []byte("not a certificate"), 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(keyPath, []byte("not a key"), 0o600); err != nil {
					t.Fatal(err)
				}
				return certPath, keyPath
			},
		},
		{
			name: "mismatched key",
			material: func(t *testing.T) (string, string) {
				certPath, _ := writeTestCertificate(t)
				_, otherKeyPath := writeTestCertificate(t)
				return certPath, otherKeyPath
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			certPath, keyPath := tt.material(t)
			runner := &fakeRunner{}
			validator, err := xray.NewCommandValidator(xray.ValidatorConfig{
				BinaryPath: writeFakeBinary(t, "fake-xray"), Runner: runner,
			})
			if err != nil {
				t.Fatalf("NewCommandValidator: %v", err)
			}
			report, err := validator.Validate(context.Background(), writeTLSCandidate(t, certPath, keyPath), nil)
			if err != nil {
				t.Fatalf("Validate: %v", err)
			}
			if report.Valid || len(report.Errors) == 0 {
				t.Fatalf("report = %+v, want an invalid TLS report", report)
			}
			if runner.name != "" {
				t.Fatal("Xray was invoked before TLS material passed preflight validation")
			}
		})
	}
}

func TestCommandValidatorRunsXrayAfterTLSMaterialPassesPreflight(t *testing.T) {
	certPath, keyPath := writeTestCertificate(t)
	runner := &fakeRunner{}
	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{
		BinaryPath: writeFakeBinary(t, "fake-xray"), Runner: runner,
	})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	report, err := validator.Validate(context.Background(), writeTLSCandidate(t, certPath, keyPath), nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid || runner.name == "" {
		t.Fatalf("report = %+v, runner = %q; want Xray validation", report, runner.name)
	}
}

func TestCommandValidatorRunsTheFixedArgvWithoutAShell(t *testing.T) {
	binary := writeFakeBinary(t, "fake-xray-binary")
	runner := &fakeRunner{output: []byte("Configuration OK.\n")}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{
		BinaryPath: binary,
		Runner:     runner,
	})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}

	candidate := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(candidate, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	report, err := validator.Validate(context.Background(), candidate, nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !report.Valid {
		t.Fatalf("report = %+v, want valid", report)
	}
	if runner.name != binary {
		t.Fatalf("the validator executed %q, want %q", runner.name, binary)
	}
	want := []string{"run", "-test", "-c", candidate}
	if len(runner.args) != len(want) {
		t.Fatalf("argv = %v, want %v", runner.args, want)
	}
	for i := range want {
		if runner.args[i] != want[i] {
			t.Fatalf("argv = %v, want %v", runner.args, want)
		}
	}
}

func TestCommandValidatorMapsANonZeroExitToAnInvalidReport(t *testing.T) {
	binary := writeFakeBinary(t, "fake-xray-binary")
	runner := &fakeRunner{output: []byte("Failed to start: main: failed to load config files.\n"), err: errExitOne}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary, Runner: runner})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	candidate := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(candidate, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	report, err := validator.Validate(context.Background(), candidate, nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if report.Valid {
		t.Fatal("a non-zero exit produced a valid report")
	}
	if len(report.Errors) == 0 {
		t.Fatal("the report carries no error detail")
	}
	if !strings.Contains(report.Errors[0], "failed to load config") {
		t.Fatalf("the report %q does not carry the validation output", report.Errors)
	}
}

func TestCommandValidatorRedactsSecretsFromOutput(t *testing.T) {
	binary := writeFakeBinary(t, "fake-xray-binary")
	const secret = "super-secret-trojan-password"
	runner := &fakeRunner{output: []byte("invalid client password " + secret + " at inbound trojan-tls\n"), err: errExitOne}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary, Runner: runner})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	candidate := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(candidate, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	report, err := validator.Validate(context.Background(), candidate, []string{secret})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	for _, message := range report.Errors {
		if strings.Contains(message, secret) {
			t.Fatalf("the report %q leaks the secret", message)
		}
	}
	if !strings.Contains(strings.Join(report.Errors, "\n"), "[REDACTED]") {
		t.Fatalf("the report %q does not mark the redacted value", report.Errors)
	}
}

func TestCommandValidatorRecordsTheBinaryIdentity(t *testing.T) {
	binary := writeFakeBinary(t, "fake-xray-binary")
	runner := &fakeRunner{output: []byte("Configuration OK.\n")}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary, Runner: runner})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	candidate := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(candidate, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}
	report, err := validator.Validate(context.Background(), candidate, nil)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	sum := sha256.Sum256([]byte("fake-xray-binary"))
	if report.BinarySHA256 != hex.EncodeToString(sum[:]) {
		t.Fatalf("BinarySHA256 = %q, want the sha256 of the binary", report.BinarySHA256)
	}
	if report.Validator == "" {
		t.Fatal("the report does not identify the validator")
	}
}

func TestCommandValidatorTimesOut(t *testing.T) {
	binary := writeFakeBinary(t, "fake-xray-binary")
	runner := &fakeRunner{block: true}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{
		BinaryPath: binary,
		Runner:     runner,
		Timeout:    100 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	candidate := filepath.Join(t.TempDir(), "candidate.json")
	if err := os.WriteFile(candidate, []byte(`{}`), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	start := time.Now()
	_, err = validator.Validate(context.Background(), candidate, nil)
	if err == nil {
		t.Fatal("Validate succeeded, want a timeout error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("Validate did not honor the bounded timeout")
	}
}

func TestNewCommandValidatorRejectsAMissingBinary(t *testing.T) {
	_, err := xray.NewCommandValidator(xray.ValidatorConfig{
		BinaryPath: filepath.Join(t.TempDir(), "absent-xray"),
		Runner:     &fakeRunner{},
	})
	if err == nil {
		t.Fatal("NewCommandValidator accepted a missing binary")
	}
}

// TestCommandValidatorDoesNotLeakTLSPaths makes TLS preflight fail on a path
// containing a marker and verifies the generic report does not disclose it.
// Runner-output redaction is covered separately with the injected runner.
func TestCommandValidatorDoesNotLeakTLSPaths(t *testing.T) {
	binary := os.Getenv("NETDOCK_XRAY_BINARY")
	if binary == "" {
		t.Skip("NETDOCK_XRAY_BINARY is not set")
	}

	const marker = "leakmarker-not-a-real-secret"
	missingDir := filepath.Join(t.TempDir(), marker)
	content := `{
  "inbounds": [
    {
      "tag": "trojan-tls",
      "listen": "0.0.0.0",
      "port": 8443,
      "protocol": "trojan",
      "settings": {"clients": [{"email": "nd:u", "level": 0, "password": "x"}]},
      "streamSettings": {
        "network": "tcp",
        "security": "tls",
        "tlsSettings": {
          "certificates": [
            {"certificateFile": "` + filepath.Join(missingDir, "cert.pem") + `",
             "keyFile": "` + filepath.Join(missingDir, "key.pem") + `"}
          ]
        }
      }
    }
  ]
}
`
	candidate := filepath.Join(t.TempDir(), "broken.json")
	if err := os.WriteFile(candidate, []byte(content), 0o600); err != nil {
		t.Fatalf("write candidate: %v", err)
	}

	validator, err := xray.NewCommandValidator(xray.ValidatorConfig{BinaryPath: binary})
	if err != nil {
		t.Fatalf("NewCommandValidator: %v", err)
	}
	report, err := validator.Validate(context.Background(), candidate, []string{marker})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if report.Valid {
		t.Fatal("xray accepted the deliberately broken configuration")
	}
	joined := strings.Join(report.Errors, "\n")
	if strings.Contains(joined, marker) {
		t.Fatalf("the report leaks the marker: %q", joined)
	}
	if !strings.Contains(joined, "TLS preflight") {
		t.Fatalf("the report does not identify TLS preflight: %q", joined)
	}
}

func errorsIsInvalidArgument(err error) bool {
	return err != nil && errors.Is(err, core.ErrInvalidArgument)
}

// errExitOne stands in for an exit status of 1.
var errExitOne = &exitError{code: 1}

type exitError struct{ code int }

func (e *exitError) Error() string { return "exit status 1" }

func (e *exitError) ExitCode() int { return e.code }
