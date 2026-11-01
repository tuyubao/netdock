// Package inbound owns the desired inbound configuration of a node: the
// reviewed Trojan/VLESS + TLS inbound rows, their controlled TLS references,
// and the fenced mutation path that keeps nodes.desired_generation in step
// with every change.
//
// The package never accepts a filesystem path, command, systemd unit or gRPC
// endpoint from a caller. TLS material is addressed by a reference name that
// the resolver maps to a file inside the server-controlled TLS directory.
package inbound

import (
	"context"
	"errors"

	"netdock/internal/core"
)

// Error classes of the inbound package.
var (
	// ErrRevisionConflict marks an update or delete whose expected revision
	// is no longer current.
	ErrRevisionConflict = errors.New("inbound: revision conflict")
	// ErrInUse marks a delete refused because user credentials reference the
	// inbound. The foreign keys of the ledger and operations keep the
	// credential rows alive, so the inbound can never be physically removed.
	ErrInUse = errors.New("inbound: the inbound is referenced by user credentials")
)

// TLSRef is the controlled reference form of TLS material. It never carries a
// filesystem path: CertificateRef and KeyRef name files inside the configured
// TLS directory and are validated by TLSResolver.
type TLSRef struct {
	// ServerName is the optional TLS server name (SNI) rendered into the
	// inbound configuration.
	ServerName string
	// CertificateRef names the certificate file inside the TLS directory.
	CertificateRef string
	// KeyRef names the private key file inside the TLS directory.
	KeyRef string
	// ALPN is the negotiated protocol list. It is normalized (sorted,
	// deduplicated) before rendering.
	ALPN []string
}

// Inbound is one desired inbound row.
type Inbound struct {
	// ID is the inbound identifier.
	ID string
	// NodeID is the owning node.
	NodeID string
	// Tag is the Xray inbound tag. It is unique per node.
	Tag string
	// Protocol is trojan or vless. It is immutable after creation.
	Protocol core.Protocol
	// Enabled reports whether the inbound is rendered.
	Enabled bool
	// ListenAddress is an IP literal; hostnames are not accepted.
	ListenAddress string
	// Port is the listening port.
	Port uint32
	// AdvertisedPort is the optional public port published in subscriptions
	// and public diagnostics. It is never inferred from Port.
	AdvertisedPort *uint32
	// Revision is the optimistic concurrency token of the row.
	Revision int64
	// DesiredGeneration is the node desired generation after the mutation.
	// It is zero on direct repository reads that do not resolve it.
	DesiredGeneration int64
	// TLS is the controlled TLS reference of the inbound.
	TLS TLSRef
	// CreatedAtMs and UpdatedAtMs come from the database clock.
	CreatedAtMs, UpdatedAtMs int64

	// rawTLS is the stored tls_json column. It is used to preserve a legacy
	// row whose TLS reference cannot be reconstructed from a path. It never
	// enters an API response.
	rawTLS []byte
}

// MutationGate refuses desired-state writes on a node whose latest deployment
// is DEGRADED. It is implemented by the deployment repository.
type MutationGate interface {
	AssertNodeMutable(ctx context.Context, nodeID string) error
}
