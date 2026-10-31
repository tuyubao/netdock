package xray

import (
	"context"
	"fmt"

	"netdock/internal/core"
)

const (
	// SupportedCoreVersion is the Xray-core version the generated protobuf
	// stubs were produced from. The adapter refuses to work with a core
	// that is not on the allowed list.
	SupportedCoreVersion = "26.10.21"
)

// SupportedCoreVersions is the default allow list of core versions.
var SupportedCoreVersions = []string{SupportedCoreVersion}

// VersionProbe reports the version of the running core.
//
// The Xray gRPC API does not expose the version of the core, so the
// observation has to come from outside the API, for example from the version
// output of the core binary.
type VersionProbe interface {
	// CoreVersion returns the version of the running core.
	CoreVersion(ctx context.Context) (string, error)
}

// resolveCoreVersion applies the version gate.
//
// The configured version has to be on the allow list, and the version the
// probe observes has to be on the allow list as well. A core whose version is
// unknown is rejected instead of being used for write operations.
func resolveCoreVersion(cfg Config) (string, error) {
	allowed := cfg.AllowedCoreVersions
	if len(allowed) == 0 {
		allowed = SupportedCoreVersions
	}
	wanted := cfg.CoreVersion
	if wanted == "" {
		wanted = SupportedCoreVersion
	}
	if !containsVersion(allowed, wanted) {
		return "", core.NewError(core.ErrVersionMismatch, "New",
			fmt.Sprintf("the core version %q is not allowed", wanted))
	}

	if cfg.VersionProbe == nil {
		// Fail closed: an unobservable core version is never treated as
		// verified. P1.3 supplies a real VersionProbe.
		return "", core.NewError(core.ErrVersionMismatch, "New",
			"the core version could not be observed: no version probe is configured")
	}

	ctx, cancel := context.WithTimeout(context.Background(), defaultProbeTimeout)
	defer cancel()
	observed, err := cfg.VersionProbe.CoreVersion(ctx)
	if err != nil {
		return "", core.NewError(core.ErrVersionMismatch, "New",
			fmt.Sprintf("the version of the core could not be determined: %v", err))
	}
	if !containsVersion(allowed, observed) {
		return "", core.NewError(core.ErrVersionMismatch, "New",
			fmt.Sprintf("the core reports version %q, which is not allowed", observed))
	}
	return observed, nil
}

// containsVersion reports whether version is part of allowed.
func containsVersion(allowed []string, version string) bool {
	for _, candidate := range allowed {
		if candidate == version {
			return true
		}
	}
	return false
}
