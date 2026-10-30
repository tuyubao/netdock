// Package xray implements the NetDock core adapter for Xray-core.
//
// The adapter speaks the official Xray gRPC API (HandlerService and
// StatsService) over the protobuf stubs that were generated from the
// Xray-core v26.10.21 sources; see internal/xraypb/MANIFEST.md.
//
// Every call is bounded by an explicit deadline, the API endpoint is restricted
// to the loopback interface, and neither credentials nor raw protobuf payloads
// are ever written to the log.
package xray

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	"netdock/internal/core"
	proxymancmd "netdock/internal/xraypb/app/proxyman/command"
	statscmd "netdock/internal/xraypb/app/stats/command"
)

const (
	// DefaultAPIAddress is the only Xray API endpoint NetDock talks to.
	DefaultAPIAddress = "127.0.0.1:10085"
	// DefaultCallTimeout bounds a single gRPC call.
	DefaultCallTimeout = 5 * time.Second
	// defaultProbeTimeout bounds the version probe.
	defaultProbeTimeout = 5 * time.Second
)

var defaultAPIHost, defaultAPIPort = splitAddress(DefaultAPIAddress)

// Config configures the Xray adapter.
type Config struct {
	// APIAddress is the Xray API endpoint. It defaults to
	// DefaultAPIAddress and is restricted to the loopback interface.
	APIAddress string
	// CoreVersion is the Xray-core version the adapter is allowed to work
	// with. It defaults to SupportedCoreVersion.
	CoreVersion string
	// AllowedCoreVersions is the set of accepted core versions. It
	// defaults to SupportedCoreVersions.
	AllowedCoreVersions []string
	// CallTimeout bounds a single gRPC call. It defaults to
	// DefaultCallTimeout.
	CallTimeout time.Duration
	// Logger receives the operational events of the adapter. It defaults to
	// slog.Default(). The adapter never logs credentials or payloads.
	Logger *slog.Logger
	// VersionProbe reports the version of the running core. It is
	// optional: without it the adapter reports the pinned version.
	VersionProbe VersionProbe
}

// Adapter is the Xray implementation of the core contracts.
type Adapter struct {
	conn        *grpc.ClientConn
	handler     proxymancmd.HandlerServiceClient
	stats       statscmd.StatsServiceClient
	apiAddress  string
	version     string
	callTimeout time.Duration
	logger      *slog.Logger
}

// The adapter implements the observing part of CoreAdapter and the runtime
// contracts. Rendering and activation belong to later phases.
var (
	_ core.RuntimeObserver      = (*Adapter)(nil)
	_ core.RuntimeUserManager   = (*Adapter)(nil)
	_ core.TrafficCounterReader = (*Adapter)(nil)
)

// New builds an adapter for the Xray gRPC API.
//
// It fails when the API address is not the loopback endpoint, when the core
// version is not allowed, or when the version probe reports a version that is
// not allowed.
func New(cfg Config) (*Adapter, error) {
	address, err := resolveAPIAddress(cfg.APIAddress)
	if err != nil {
		return nil, err
	}
	version, err := resolveCoreVersion(cfg)
	if err != nil {
		return nil, err
	}

	conn, err := grpc.NewClient(
		address,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{
			Time:                30 * time.Second,
			Timeout:             10 * time.Second,
			PermitWithoutStream: true,
		}),
	)
	if err != nil {
		return nil, core.NewError(core.ErrUnavailable, "New", "the API connection could not be created")
	}

	return newAdapter(cfg, conn, address, version), nil
}

// newAdapter assembles an adapter around an already validated connection.
//
// It is separate from New so that the tests can point the adapter at an
// in-process fake server without widening the address validation that the
// production constructor applies.
func newAdapter(cfg Config, conn *grpc.ClientConn, address, version string) *Adapter {
	callTimeout := cfg.CallTimeout
	if callTimeout <= 0 {
		callTimeout = DefaultCallTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Adapter{
		conn:        conn,
		handler:     proxymancmd.NewHandlerServiceClient(conn),
		stats:       statscmd.NewStatsServiceClient(conn),
		apiAddress:  address,
		version:     version,
		callTimeout: callTimeout,
		logger:      logger,
	}
}

// Close releases the API connection.
func (a *Adapter) Close() error {
	if a.conn == nil {
		return nil
	}
	return a.conn.Close()
}

// Identity returns the identity of the core the adapter is talking to.
func (a *Adapter) Identity(ctx context.Context) (core.CoreIdentity, error) {
	return core.CoreIdentity{
		Kind:       "xray",
		Version:    a.version,
		APIAddress: a.apiAddress,
	}, nil
}

// Capabilities declares what the Xray core supports.
//
// Dynamic user mutation is supported for Trojan and VLESS and keeps the
// connections that are already established, but the users only live in the
// memory of the core, so NetDock has to write a recovery checkpoint before a
// mutation. Full configuration apply is not claimed here: it belongs to the
// deterministic renderer.
func (a *Adapter) Capabilities(ctx context.Context) core.CapabilitySet {
	return core.CapabilitySet{
		DynamicUsers: map[core.Protocol]core.MutationCapability{
			core.ProtocolTrojan: {
				Supported:                true,
				PreservesExistingStreams: true,
				Persistence:              core.MutationPersistenceExternalCheckpoint,
			},
			core.ProtocolVLESS: {
				Supported:                true,
				PreservesExistingStreams: true,
				Persistence:              core.MutationPersistenceExternalCheckpoint,
			},
		},
		UserTraffic: core.TrafficCapability{
			Supported:   true,
			Granularity: "PER_USER_DIRECTION",
			Cumulative:  true,
		},
		FullConfigApply: core.ApplyCapability{
			Supported: false,
			Atomic:    false,
		},
		ConnectionControl: core.ConnectionCapability{
			SelectiveDisconnect: false,
			DropAllOnRestart:    true,
		},
	}
}

// call runs one gRPC call under an explicit deadline and normalizes its
// error.
//
// The log records the operation and the error class only. Credentials and raw
// protobuf payloads are never logged, and the detail of an error is kept out
// of the record so that a message produced by the core cannot leak a user
// secret through the log.
func (a *Adapter) call(ctx context.Context, op string, fn func(context.Context) error) error {
	callCtx, cancel := context.WithTimeout(ctx, a.callTimeout)
	defer cancel()

	if err := fn(callCtx); err != nil {
		normalized := classifyError(op, err)
		class := "core: unknown"
		if classified := core.ClassOf(normalized); classified != nil {
			class = classified.Error()
		}
		a.logger.Warn("xray api call failed",
			slog.String("op", op),
			slog.String("class", class),
		)
		return normalized
	}
	a.logger.Debug("xray api call succeeded", slog.String("op", op))
	return nil
}

// resolveAPIAddress validates the API endpoint.
//
// NetDock only ever talks to the Xray API on 127.0.0.1:10085. The endpoint is
// not accepted from a request and cannot be widened by configuration, so a
// misconfiguration cannot expose the core management interface on another
// interface or port.
func resolveAPIAddress(address string) (string, error) {
	if address == "" {
		return DefaultAPIAddress, nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", core.NewError(core.ErrInvalidArgument, "New", fmt.Sprintf("malformed API address %q", address))
	}
	if host != defaultAPIHost || port != strconv.Itoa(defaultAPIPort) {
		return "", core.NewError(core.ErrInvalidArgument, "New",
			fmt.Sprintf("the Xray API address must be %s, got %q", DefaultAPIAddress, address))
	}
	return DefaultAPIAddress, nil
}

// splitAddress splits a host:port pair.
func splitAddress(address string) (string, int) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return host, 0
	}
	return host, number
}

// classifyError maps a gRPC error onto the normalized core error classes.
func classifyError(op string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrDeadlineExceeded, op, "the core did not answer in time")
	}
	if errors.Is(err, context.Canceled) {
		return core.NewError(core.ErrUnavailable, op, "the call was cancelled")
	}

	state, ok := status.FromError(err)
	if !ok {
		return core.NewError(core.ErrUnavailable, op, err.Error())
	}
	switch state.Code() {
	case codes.OK:
		return nil
	case codes.InvalidArgument:
		return core.NewError(core.ErrInvalidArgument, op, state.Message())
	case codes.NotFound:
		return core.NewError(core.ErrNotFound, op, state.Message())
	case codes.AlreadyExists:
		return core.NewError(core.ErrAlreadyExists, op, state.Message())
	case codes.PermissionDenied, codes.Unauthenticated:
		return core.NewError(core.ErrPermissionDenied, op, state.Message())
	case codes.DeadlineExceeded:
		return core.NewError(core.ErrDeadlineExceeded, op, state.Message())
	case codes.Unavailable:
		return core.NewError(core.ErrUnavailable, op, state.Message())
	}

	// Xray reports application level failures as codes.Unknown and describes
	// them in the message, so the message has to be inspected.
	message := state.Message()
	lower := strings.ToLower(message)
	switch {
	case strings.Contains(lower, "already exists"):
		return core.NewError(core.ErrAlreadyExists, op, message)
	case strings.Contains(lower, "failed to get handler"), strings.Contains(lower, "not found"):
		return core.NewError(core.ErrNotFound, op, message)
	case strings.Contains(lower, "not a usermanager"):
		return core.NewError(core.ErrUnsupported, op, message)
	case strings.Contains(lower, "failed to parse user"),
		strings.Contains(lower, "unknown operation"),
		strings.Contains(lower, "not an inbound operation"):
		return core.NewError(core.ErrInvalidArgument, op, message)
	}
	return core.NewError(core.ErrUnavailable, op, message)
}
