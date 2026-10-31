package process

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"netdock/internal/core"
)

// DefaultVersionTimeout bounds one version observation.
const DefaultVersionTimeout = 5 * time.Second

// versionPattern matches a dotted numeric version, for example 26.10.21.
var versionPattern = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+$`)

// VersionProbeConfig configures a BinaryVersionProbe.
type VersionProbeConfig struct {
	// BinaryPath is the pinned Xray binary, referenced by configuration
	// only. It must be absolute so the probe cannot be redirected through
	// PATH.
	BinaryPath string
	// Runner overrides the command runner; tests inject a fake.
	Runner CommandRunner
	// Timeout bounds one observation.
	Timeout time.Duration
}

// BinaryVersionProbe observes the core version by running the pinned binary
// with the fixed argv `version`. The gRPC API carries no version RPC, so
// this is the only trustworthy observation source.
type BinaryVersionProbe struct {
	binaryPath string
	runner     CommandRunner
	timeout    time.Duration
}

// NewBinaryVersionProbe returns a probe. A relative binary path is rejected.
func NewBinaryVersionProbe(cfg VersionProbeConfig) (*BinaryVersionProbe, error) {
	if strings.TrimSpace(cfg.BinaryPath) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "process.NewBinaryVersionProbe", "binary path is required")
	}
	if !filepath.IsAbs(cfg.BinaryPath) {
		return nil, core.NewErrorf(core.ErrInvalidArgument, "process.NewBinaryVersionProbe",
			"binary path %q must be absolute", cfg.BinaryPath)
	}
	runner := cfg.Runner
	if runner == nil {
		runner = execRunner{}
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultVersionTimeout
	}
	return &BinaryVersionProbe{binaryPath: cfg.BinaryPath, runner: runner, timeout: timeout}, nil
}

// CoreVersion returns the observed core version. An unparsable output, a
// timeout, or a non-zero exit is an error: an unobservable version must
// never be treated as validated.
func (p *BinaryVersionProbe) CoreVersion(ctx context.Context) (string, error) {
	const op = "process.BinaryVersionProbe.CoreVersion"
	callCtx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	output, err := p.runner.Run(callCtx, p.binaryPath, "version")
	if callCtx.Err() != nil {
		return "", core.NewErrorf(core.ErrDeadlineExceeded, op,
			"the version command did not finish within %s", p.timeout)
	}
	if err != nil {
		return "", core.NewErrorf(core.ErrUnavailable, op, "the version command failed: %s", redactCommandOutput(output, err))
	}

	version, ok := parseVersionOutput(output)
	if !ok {
		return "", core.NewError(core.ErrAbnormalResponse, op, "the version output carries no parseable version")
	}
	return version, nil
}

// parseVersionOutput extracts the version from the Xray version banner:
//
//	Xray 26.10.21 (Xray, Penetrates Everything.) 1b1647c (go1.27.3 linux/amd64)
func parseVersionOutput(output []byte) (string, bool) {
	for _, field := range strings.Fields(string(output)) {
		field = strings.Trim(field, "()[],")
		if versionPattern.MatchString(field) {
			return field, true
		}
	}
	return "", false
}
