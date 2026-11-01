package xray

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"netdock/internal/core"
)

// The management API is fixed. It is never taken from desired state, so a
// managed inbound cannot move or expose the Xray API listener.
const (
	apiInboundTag      = "api"
	apiListenAddress   = "127.0.0.1"
	apiListenPort      = 10085
	apiInboundProtocol = "dokodemo-door"
	apiOutboundTag     = "direct"
)

// reservedTags lists the tags the renderer generates itself. A desired
// inbound using one of them is rejected instead of being silently shadowed.
var reservedTags = map[string]bool{apiInboundTag: true}

// Renderer turns a kernel-independent DesiredConfig into a complete Xray
// configuration.
//
// The renderer is deterministic: the same desired configuration always
// produces the same bytes, independent of the order of the input slices.
// Inbounds are ordered by tag, users by runtime key, and every optional
// block is either fixed or omitted, so a diff between two revisions only
// shows real changes.
type Renderer struct{}

// NewRenderer returns a renderer.
func NewRenderer() *Renderer { return &Renderer{} }

// Render validates the desired configuration and renders the complete Xray
// JSON. Validation is semantic, not just syntactic: duplicate tags, runtime
// keys, or listeners, unknown protocols, protocol and credential mismatches,
// and missing TLS material are rejected with an invalid-argument class.
//
// Errors never carry a credential. The rendered content does contain the
// user credentials: it is the recovery configuration Xray loads on restart,
// and it must never be logged, audited, or returned over the API.
func (r *Renderer) Render(desired core.DesiredConfig) (core.RenderedConfig, error) {
	const op = "xray.Render"

	inbounds, levels, err := normalizeDesired(desired)
	if err != nil {
		return core.RenderedConfig{}, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}

	config := xrayConfig{
		API: &xrayAPI{
			Tag:      apiInboundTag,
			Services: []string{"HandlerService", "StatsService"},
		},
		Stats: &xrayStats{},
		Policy: &xrayPolicy{
			Levels: levels,
			System: &xraySystemPolicy{
				StatsInboundUplink:    true,
				StatsInboundDownlink:  true,
				StatsOutboundUplink:   true,
				StatsOutboundDownlink: true,
			},
		},
		Inbounds:  append([]xrayInbound{apiInbound()}, inbounds...),
		Outbounds: []xrayOutbound{{Protocol: "freedom", Tag: apiOutboundTag}},
		Routing: &xrayRouting{Rules: []xrayRoutingRule{{
			Type:        "field",
			InboundTag:  []string{apiInboundTag},
			OutboundTag: apiInboundTag,
		}}},
	}

	content, err := json.MarshalIndent(config, "", "  ")
	if err != nil {
		return core.RenderedConfig{}, core.NewErrorf(core.ErrInternal, op, "marshal configuration: %v", err)
	}
	content = append(content, '\n')

	sum := sha256.Sum256(content)
	return core.RenderedConfig{
		Revision: desired.Revision,
		Content:  content,
		Digest:   hex.EncodeToString(sum[:]),
	}, nil
}

// normalizeDesired validates the desired configuration and returns the
// rendered business inbounds together with the policy levels they use.
func normalizeDesired(desired core.DesiredConfig) ([]xrayInbound, map[string]xrayLevelPolicy, error) {
	if len(desired.Inbounds) == 0 {
		return nil, nil, errors.New("at least one inbound is required")
	}

	seenTags := map[string]bool{}
	seenKeys := map[string]bool{}
	seenListeners := map[string]bool{}
	enabledLevels := map[uint32]bool{}

	sorted := make([]core.DesiredInbound, len(desired.Inbounds))
	copy(sorted, desired.Inbounds)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Tag < sorted[j].Tag })

	rendered := make([]xrayInbound, 0, len(sorted))
	for _, inbound := range sorted {
		if err := validateInbound(&inbound, desired.Portable, seenTags, seenKeys, seenListeners); err != nil {
			return nil, nil, err
		}
		if !inbound.Enabled {
			continue
		}

		users := make([]core.DesiredUser, len(inbound.Users))
		copy(users, inbound.Users)
		sort.Slice(users, func(i, j int) bool { return users[i].RuntimeKey < users[j].RuntimeKey })

		clients := make([]xrayClient, 0, len(users))
		for _, user := range users {
			if !user.Enabled {
				continue
			}
			enabledLevels[user.Level] = true
			clients = append(clients, renderClient(inbound.Protocol, user))
		}
		rendered = append(rendered, renderInbound(inbound, clients, desired.Portable))
	}

	levels := map[string]xrayLevelPolicy{"0": {StatsUserUplink: true, StatsUserDownlink: true}}
	for level := range enabledLevels {
		levels[strconv.FormatUint(uint64(level), 10)] = xrayLevelPolicy{
			StatsUserUplink:   true,
			StatsUserDownlink: true,
		}
	}
	return rendered, levels, nil
}

// validateInbound performs the NetDock semantic checks of the architecture:
// tag and runtime key uniqueness across the whole node, listener conflicts,
// protocol support, and protocol/credential agreement.
func validateInbound(inbound *core.DesiredInbound, portable bool, seenTags, seenKeys, seenListeners map[string]bool) error {
	if strings.TrimSpace(inbound.Tag) == "" {
		return errors.New("inbound tag is required")
	}
	if reservedTags[inbound.Tag] {
		return fmt.Errorf("inbound tag %q is reserved", inbound.Tag)
	}
	if seenTags[inbound.Tag] {
		return fmt.Errorf("duplicate inbound tag %q", inbound.Tag)
	}
	seenTags[inbound.Tag] = true

	switch inbound.Protocol {
	case core.ProtocolTrojan, core.ProtocolVLESS:
	case core.ProtocolUnknown:
		return fmt.Errorf("inbound %q has no protocol", inbound.Tag)
	default:
		return fmt.Errorf("inbound %q uses the unsupported protocol %q", inbound.Tag, inbound.Protocol)
	}

	if strings.TrimSpace(inbound.ListenAddress) == "" {
		return fmt.Errorf("inbound %q has no listen address", inbound.Tag)
	}
	if inbound.Port == 0 || inbound.Port > 65535 {
		return fmt.Errorf("inbound %q has the invalid port %d", inbound.Tag, inbound.Port)
	}
	listener := inbound.ListenAddress + ":" + strconv.FormatUint(uint64(inbound.Port), 10)
	if seenListeners[listener] {
		return fmt.Errorf("duplicate listener %q", listener)
	}
	seenListeners[listener] = true

	// Phase 1 serves Trojan and VLESS over TLS only.
	if !inbound.TLS.Enabled {
		return fmt.Errorf("inbound %q must enable TLS", inbound.Tag)
	}
	if portable {
		if strings.TrimSpace(inbound.TLS.CertificateRef) == "" || strings.TrimSpace(inbound.TLS.KeyRef) == "" {
			return fmt.Errorf("inbound %q has no controlled TLS reference", inbound.Tag)
		}
	} else {
		if strings.TrimSpace(inbound.TLS.CertificatePath) == "" {
			return fmt.Errorf("inbound %q has no TLS certificate path", inbound.Tag)
		}
		if strings.TrimSpace(inbound.TLS.KeyPath) == "" {
			return fmt.Errorf("inbound %q has no TLS key path", inbound.Tag)
		}
	}

	for _, user := range inbound.Users {
		if strings.TrimSpace(user.RuntimeKey) == "" {
			return fmt.Errorf("inbound %q has a user without a runtime key", inbound.Tag)
		}
		if seenKeys[user.RuntimeKey] {
			return fmt.Errorf("duplicate runtime key %q", user.RuntimeKey)
		}
		seenKeys[user.RuntimeKey] = true

		if user.Credential.Protocol != inbound.Protocol {
			return fmt.Errorf("inbound %q has a user whose credential belongs to a different protocol", inbound.Tag)
		}
		if strings.TrimSpace(user.Credential.Secret) == "" {
			return fmt.Errorf("inbound %q has a user without a credential", inbound.Tag)
		}
	}
	return nil
}

// renderClient builds one client entry. Only the fields of the protocol are
// set, so a Trojan client never carries a VLESS id and vice versa.
func renderClient(protocol core.Protocol, user core.DesiredUser) xrayClient {
	client := xrayClient{
		Email: user.RuntimeKey,
		Level: user.Level,
	}
	switch protocol {
	case core.ProtocolTrojan:
		client.Password = user.Credential.Secret
	case core.ProtocolVLESS:
		client.ID = user.Credential.Secret
		client.Flow = user.Credential.Flow
	}
	return client
}

// renderInbound builds one business inbound. Settings and stream settings are
// shaped by the protocol; no arbitrary JSON from desired state is copied in.
func renderInbound(inbound core.DesiredInbound, clients []xrayClient, portable bool) xrayInbound {
	settings := &xrayInboundSettings{Clients: clients}
	if inbound.Protocol == core.ProtocolVLESS {
		settings.Decryption = "none"
	}

	alpn := make([]string, len(inbound.TLS.ALPN))
	copy(alpn, inbound.TLS.ALPN)
	sort.Strings(alpn)
	certificateFile, keyFile := inbound.TLS.CertificatePath, inbound.TLS.KeyPath
	if portable {
		certificateFile, keyFile = inbound.TLS.CertificateRef, inbound.TLS.KeyRef
	}

	return xrayInbound{
		Tag:      inbound.Tag,
		Listen:   inbound.ListenAddress,
		Port:     inbound.Port,
		Protocol: strings.ToLower(string(inbound.Protocol)),
		Settings: settings,
		Stream: &xrayStreamSettings{
			Network:  "tcp",
			Security: "tls",
			TLS: &xrayTLSSettings{
				ServerName: inbound.TLS.ServerName,
				Certificates: []xrayCertificate{{
					CertificateFile: certificateFile,
					KeyFile:         keyFile,
				}},
				ALPN: alpn,
			},
		},
	}
}

// apiInbound is the fixed management listener. It is always present and
// always bound to loopback, so the management API cannot be exposed by
// desired state.
func apiInbound() xrayInbound {
	return xrayInbound{
		Tag:      apiInboundTag,
		Listen:   apiListenAddress,
		Port:     apiListenPort,
		Protocol: apiInboundProtocol,
		Settings: &xrayInboundSettings{Address: apiListenAddress},
	}
}

// The wire format below is the subset of the Xray JSON schema NetDock
// generates. The renderer owns every field: a new field is an explicit,
// reviewable change, never a copy of an arbitrary desired-state payload.
type xrayConfig struct {
	API       *xrayAPI       `json:"api,omitempty"`
	Stats     *xrayStats     `json:"stats,omitempty"`
	Policy    *xrayPolicy    `json:"policy,omitempty"`
	Inbounds  []xrayInbound  `json:"inbounds"`
	Outbounds []xrayOutbound `json:"outbounds"`
	Routing   *xrayRouting   `json:"routing,omitempty"`
}

type xrayAPI struct {
	Tag      string   `json:"tag"`
	Services []string `json:"services"`
}

type xrayStats struct{}

type xrayPolicy struct {
	Levels map[string]xrayLevelPolicy `json:"levels"`
	System *xraySystemPolicy          `json:"system,omitempty"`
}

type xrayLevelPolicy struct {
	StatsUserUplink   bool `json:"statsUserUplink"`
	StatsUserDownlink bool `json:"statsUserDownlink"`
}

type xraySystemPolicy struct {
	StatsInboundUplink    bool `json:"statsInboundUplink"`
	StatsInboundDownlink  bool `json:"statsInboundDownlink"`
	StatsOutboundUplink   bool `json:"statsOutboundUplink"`
	StatsOutboundDownlink bool `json:"statsOutboundDownlink"`
}

type xrayInbound struct {
	Tag      string               `json:"tag"`
	Listen   string               `json:"listen,omitempty"`
	Port     uint32               `json:"port"`
	Protocol string               `json:"protocol"`
	Settings *xrayInboundSettings `json:"settings"`
	Stream   *xrayStreamSettings  `json:"streamSettings,omitempty"`
}

type xrayInboundSettings struct {
	Address    string       `json:"address,omitempty"`
	Clients    []xrayClient `json:"clients,omitempty"`
	Decryption string       `json:"decryption,omitempty"`
}

type xrayClient struct {
	Email    string `json:"email"`
	Level    uint32 `json:"level"`
	Password string `json:"password,omitempty"`
	ID       string `json:"id,omitempty"`
	Flow     string `json:"flow,omitempty"`
}

type xrayStreamSettings struct {
	Network  string           `json:"network"`
	Security string           `json:"security"`
	TLS      *xrayTLSSettings `json:"tlsSettings,omitempty"`
}

type xrayTLSSettings struct {
	ServerName   string            `json:"serverName,omitempty"`
	Certificates []xrayCertificate `json:"certificates"`
	ALPN         []string          `json:"alpn,omitempty"`
}

type xrayCertificate struct {
	CertificateFile string `json:"certificateFile"`
	KeyFile         string `json:"keyFile"`
}

type xrayOutbound struct {
	Protocol string `json:"protocol"`
	Tag      string `json:"tag,omitempty"`
}

type xrayRouting struct {
	Rules []xrayRoutingRule `json:"rules"`
}

type xrayRoutingRule struct {
	Type        string   `json:"type"`
	InboundTag  []string `json:"inboundTag"`
	OutboundTag string   `json:"outboundTag"`
}

// --- Command validation ---

// CommandRunner runs the validator binary. It exists so tests can assert the
// fixed argv without executing anything; the production implementation is
// execRunner.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// ValidatorConfig configures a CommandValidator.
type ValidatorConfig struct {
	// BinaryPath is the absolute path of the pinned Xray binary.
	BinaryPath string
	// Timeout bounds one validation run. It defaults to 15 seconds.
	Timeout time.Duration
	// Runner overrides the command runner; tests inject a fake.
	Runner CommandRunner
}

// DefaultValidatorTimeout bounds one `xray run -test` invocation.
const DefaultValidatorTimeout = 15 * time.Second

// CommandValidator validates a candidate by running the pinned Xray binary
// with the fixed argv `run -test -c <candidate>`. It never uses a shell and
// never interpolates desired state into the command line.
type CommandValidator struct {
	binaryPath   string
	binarySHA256 string
	timeout      time.Duration
	runner       CommandRunner
}

// NewCommandValidator returns a validator and pins the identity of the
// binary by its SHA-256. A missing or unreadable binary is an error: NetDock
// must not report a configuration as validated without a validator.
func NewCommandValidator(cfg ValidatorConfig) (*CommandValidator, error) {
	if strings.TrimSpace(cfg.BinaryPath) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "xray.NewCommandValidator", "binary path is required")
	}
	content, err := os.ReadFile(cfg.BinaryPath)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "xray.NewCommandValidator", "read validator binary %q: %v", cfg.BinaryPath, err)
	}
	sum := sha256.Sum256(content)
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultValidatorTimeout
	}
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	return &CommandValidator{
		binaryPath:   cfg.BinaryPath,
		binarySHA256: hex.EncodeToString(sum[:]),
		timeout:      timeout,
		runner:       runner,
	}, nil
}

// BinarySHA256 is the digest of the validator binary.
func (v *CommandValidator) BinarySHA256() string { return v.binarySHA256 }

// Validate runs the validator against the candidate. A non-zero exit is a
// validation result, not an error: the report carries Valid=false and the
// redacted output. An error is returned only when the validator itself could
// not run, or when the context or the timeout expired.
//
// secrets are the credentials present in the candidate; every occurrence in
// the validator output is replaced with [REDACTED] before the report leaves
// this method.
func (v *CommandValidator) Validate(ctx context.Context, candidatePath string, secrets []string) (core.ValidationReport, error) {
	const op = "xray.CommandValidator.Validate"
	if strings.TrimSpace(candidatePath) == "" {
		return core.ValidationReport{}, core.NewError(core.ErrInvalidArgument, op, "candidate path is required")
	}
	if validationErr := validateTLSMaterial(candidatePath); validationErr != "" {
		return core.ValidationReport{
			Valid: false, Errors: []string{validationErr}, Validator: "netdock tls preflight",
			BinarySHA256: v.binarySHA256,
		}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()

	output, err := v.runner.Run(ctx, v.binaryPath, "run", "-test", "-c", candidatePath)
	if ctx.Err() != nil {
		return core.ValidationReport{}, core.NewErrorf(core.ErrDeadlineExceeded, op, "validation did not finish within %s", v.timeout)
	}

	report := core.ValidationReport{
		Valid:        err == nil,
		Validator:    "xray run -test",
		BinarySHA256: v.binarySHA256,
	}
	if err != nil {
		report.Errors = append(report.Errors, redactOutput(err, output, secrets))
	}
	return report, nil
}

// validateTLSMaterial closes a gap in `xray run -test`: some Xray versions
// accept malformed PEM or a certificate paired with the wrong private key.
// The candidate is untrusted input, so failures are deliberately generic and
// never include file contents or parser output.
func validateTLSMaterial(candidatePath string) string {
	content, err := os.ReadFile(candidatePath)
	if err != nil {
		return "TLS preflight could not read the candidate configuration"
	}
	var candidate struct {
		Inbounds []struct {
			StreamSettings struct {
				Security string `json:"security"`
				TLS      *struct {
					Certificates []xrayCertificate `json:"certificates"`
				} `json:"tlsSettings"`
			} `json:"streamSettings"`
		} `json:"inbounds"`
	}
	if err := json.Unmarshal(content, &candidate); err != nil {
		return "TLS preflight could not parse the candidate configuration"
	}
	for _, inbound := range candidate.Inbounds {
		if inbound.StreamSettings.Security != "tls" || inbound.StreamSettings.TLS == nil {
			continue
		}
		if len(inbound.StreamSettings.TLS.Certificates) == 0 {
			return "TLS preflight found no certificate material"
		}
		for _, certificate := range inbound.StreamSettings.TLS.Certificates {
			certPEM, certErr := os.ReadFile(certificate.CertificateFile)
			keyPEM, keyErr := os.ReadFile(certificate.KeyFile)
			if certErr != nil || keyErr != nil {
				return "TLS preflight could not read a certificate or private key"
			}
			if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
				return "TLS preflight rejected malformed or mismatched certificate material"
			}
		}
	}
	return ""
}

// redactOutput renders the validator failure without leaking a credential.
// The output is truncated so a runaway binary cannot fill the audit trail.
func redactOutput(runErr error, output []byte, secrets []string) string {
	message := strings.TrimSpace(string(output))
	if message == "" {
		message = runErr.Error()
	}
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
	}
	const maxLength = 4096
	if len(message) > maxLength {
		message = message[:maxLength] + "...[truncated]"
	}
	return message
}

// execRunner runs the validator binary directly, without a shell.
type execRunner struct{}

func (execRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	return cmd.CombinedOutput()
}
