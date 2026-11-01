package inbound

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"net"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// desiredWriteLeaseTTL bounds one inbound desired-state mutation.
const desiredWriteLeaseTTL = 30 * time.Second

// acquireAttempts and acquireWait bound the contention retry of the short
// desired-write lease. The lease is held for one transaction, so contention
// resolves in milliseconds.
const (
	acquireAttempts = 10
	acquireWait     = 100 * time.Millisecond
)

// CreateRequest is the validated input of Create.
type CreateRequest struct {
	// NodeID is the target node. It may be empty for a single-node
	// deployment, where the only node is resolved automatically.
	NodeID string
	// Tag is the unique inbound tag.
	Tag string
	// Protocol is trojan or vless.
	Protocol core.Protocol
	// ListenAddress is an IP literal.
	ListenAddress string
	// Port is the listening port.
	Port uint32
	// AdvertisedPort is the optional public port. It is never inferred from
	// the listening port.
	AdvertisedPort *uint32
	// Enabled reports whether the inbound is rendered. A disabled inbound is
	// stored but not rendered.
	Enabled bool
	// TLS is the controlled TLS reference.
	TLS TLSRef
}

// UpdateRequest patches an inbound. Only the provided fields change; the
// expected revision makes the write optimistic and conflict-reporting.
type UpdateRequest struct {
	// ID is the inbound to update.
	ID string
	// ExpectedRevision is the revision the caller observed.
	ExpectedRevision int64
	// Tag, ListenAddress, Port, Enabled and TLS are optional patches.
	Tag            *string
	ListenAddress  *string
	Port           *uint32
	AdvertisedPort *uint32
	Enabled        *bool
	TLS            *TLSRef
}

// ServiceConfig configures a Service.
type ServiceConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Repo is the inbound repository.
	Repo *Repository
	// Coordinator serializes node mutations.
	Coordinator *coordination.Coordinator
	// Gate refuses writes on a DEGRADED node. It is required.
	Gate MutationGate
	// TLS maps controlled references to existing TLS material. Control mode
	// uses a reference-only provider because the files live on the Agent.
	TLS TLSProvider
	// Logger receives identifier-only events.
	Logger *slog.Logger
}

// Service owns the inbound desired-state write path.
type Service struct {
	db     *sql.DB
	repo   *Repository
	coord  *coordination.Coordinator
	gate   MutationGate
	tls    TLSProvider
	logger *slog.Logger
}

// NewService returns a Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	switch {
	case cfg.DB == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewService", "database is required")
	case cfg.Repo == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewService", "repository is required")
	case cfg.Coordinator == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewService", "coordinator is required")
	case cfg.Gate == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewService", "deployment mutation gate is required")
	case cfg.TLS == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "inbound.NewService", "TLS resolver is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Service{db: cfg.DB, repo: cfg.Repo, coord: cfg.Coordinator, gate: cfg.Gate,
		tls: cfg.TLS, logger: logger}, nil
}

// Create validates, resolves TLS material and inserts a new inbound under the
// node mutation lease. The desired generation is bumped exactly once.
func (s *Service) Create(ctx context.Context, req CreateRequest) (*Inbound, error) {
	const op = "inbound.Service.Create"
	if err := validateTag(req.Tag); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if err := validateProtocol(req.Protocol); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if err := validateListener(req.ListenAddress, req.Port); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if err := validateAdvertisedPort(req.AdvertisedPort); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	resolved, err := s.tls.Resolve(req.TLS)
	if err != nil {
		return nil, err
	}
	tlsJSON, err := encodeTLSJSON(resolved)
	if err != nil {
		return nil, err
	}
	nodeID, err := s.resolveNode(ctx, req.NodeID)
	if err != nil {
		return nil, err
	}
	lease, err := s.acquire(ctx, nodeID, op)
	if err != nil {
		return nil, err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, nodeID); err != nil {
		return nil, err
	}

	inbound := &Inbound{
		ID: ulid.Make().String(), NodeID: nodeID, Tag: strings.TrimSpace(req.Tag),
		Protocol: req.Protocol, Enabled: req.Enabled,
		ListenAddress: strings.TrimSpace(req.ListenAddress), Port: req.Port,
		AdvertisedPort: req.AdvertisedPort, TLS: resolved.Ref,
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		if err := ensureUniqueTx(ctx, tx, nodeID, "", inbound.Tag, inbound.ListenAddress, inbound.Port); err != nil {
			return err
		}
		newGeneration, err := bumpGenerationTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if err := insertTx(ctx, tx, inbound, tlsJSON); err != nil {
			return err
		}
		inbound.DesiredGeneration = newGeneration
		return nil
	})
	if err != nil {
		s.logger.Warn("inbound create failed", slog.String("node_id", nodeID),
			slog.String("error_class", errorClassName(err)))
		return nil, err
	}
	return inbound, nil
}

// Update patches an inbound under the node mutation lease with an optimistic
// revision check. The desired generation is bumped exactly once.
func (s *Service) Update(ctx context.Context, req UpdateRequest) (*Inbound, error) {
	const op = "inbound.Service.Update"
	if strings.TrimSpace(req.ID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "inbound id is required")
	}
	if req.ExpectedRevision <= 0 {
		return nil, core.NewError(core.ErrInvalidArgument, op, "expected_revision is required")
	}
	if req.Tag == nil && req.ListenAddress == nil && req.Port == nil && req.AdvertisedPort == nil &&
		req.Enabled == nil && req.TLS == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "at least one field must be provided")
	}
	if req.Tag != nil {
		if err := validateTag(*req.Tag); err != nil {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
		}
	}

	existing, err := s.repo.Find(ctx, req.ID)
	if err != nil {
		return nil, err
	}
	var resolved *ResolvedTLS
	if req.TLS != nil {
		resolvedTLS, err := s.tls.Resolve(*req.TLS)
		if err != nil {
			return nil, err
		}
		resolved = &resolvedTLS
	}
	lease, err := s.acquire(ctx, existing.NodeID, op)
	if err != nil {
		return nil, err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, existing.NodeID); err != nil {
		return nil, err
	}

	var updated *Inbound
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, existing.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		current, err := findInboundTx(ctx, tx, req.ID)
		if err != nil {
			return err
		}
		if current.Revision != req.ExpectedRevision {
			return ErrRevisionConflict
		}
		if req.Tag != nil {
			current.Tag = strings.TrimSpace(*req.Tag)
		}
		if req.ListenAddress != nil {
			current.ListenAddress = strings.TrimSpace(*req.ListenAddress)
		}
		if req.Port != nil {
			current.Port = *req.Port
		}
		if req.AdvertisedPort != nil {
			if err := validateAdvertisedPort(req.AdvertisedPort); err != nil {
				return core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
			}
			port := *req.AdvertisedPort
			current.AdvertisedPort = &port
		}
		if req.Enabled != nil {
			current.Enabled = *req.Enabled
		}
		if resolved != nil {
			current.TLS = resolved.Ref
		}
		if err := validateListener(current.ListenAddress, current.Port); err != nil {
			return core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
		}
		tlsJSON, err := s.tlsJSONForUpdate(current, resolved)
		if err != nil {
			return err
		}
		if err := ensureUniqueTx(ctx, tx, current.NodeID, current.ID, current.Tag,
			current.ListenAddress, current.Port); err != nil {
			return err
		}
		newGeneration, err := bumpGenerationTx(ctx, tx, current.NodeID)
		if err != nil {
			return err
		}
		if err := updateTx(ctx, tx, current, req.ExpectedRevision, tlsJSON); err != nil {
			return err
		}
		current.DesiredGeneration = newGeneration
		updated = current
		return nil
	})
	if err != nil {
		s.logger.Warn("inbound update failed", slog.String("inbound_id", req.ID),
			slog.String("error_class", errorClassName(err)))
		return nil, err
	}
	return updated, nil
}

// tlsJSONForUpdate re-validates the stored reference when no new TLS patch is
// provided. A legacy row without references keeps its already-validated raw
// column: the API cannot reconstruct a reference from a path.
func (s *Service) tlsJSONForUpdate(current *Inbound, resolved *ResolvedTLS) ([]byte, error) {
	if resolved != nil {
		return encodeTLSJSON(*resolved)
	}
	if current.TLS.CertificateRef == "" || current.TLS.KeyRef == "" {
		return current.rawTLS, nil
	}
	stored, err := s.tls.Resolve(current.TLS)
	if err != nil {
		return nil, err
	}
	return encodeTLSJSON(stored)
}

// Delete removes an inbound under the node lease. An inbound referenced by
// user credentials is protected: the rows stay for the ledger, operation and
// audit history.
func (s *Service) Delete(ctx context.Context, id string, expectedRevision int64) error {
	const op = "inbound.Service.Delete"
	if strings.TrimSpace(id) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "inbound id is required")
	}
	if expectedRevision <= 0 {
		return core.NewError(core.ErrInvalidArgument, op, "expected_revision is required")
	}
	existing, err := s.repo.Find(ctx, id)
	if err != nil {
		return err
	}
	lease, err := s.acquire(ctx, existing.NodeID, op)
	if err != nil {
		return err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, existing.NodeID); err != nil {
		return err
	}

	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, existing.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		current, err := findInboundTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if current.Revision != expectedRevision {
			return ErrRevisionConflict
		}
		references, err := countCredentialsTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if references > 0 {
			return ErrInUse
		}
		if err := deleteTx(ctx, tx, id, expectedRevision); err != nil {
			return err
		}
		_, err = bumpGenerationTx(ctx, tx, current.NodeID)
		return err
	})
	if err != nil {
		if !errors.Is(err, ErrInUse) {
			s.logger.Warn("inbound delete failed", slog.String("inbound_id", id),
				slog.String("error_class", errorClassName(err)))
		}
		return err
	}
	return nil
}

// Get returns one inbound view.
func (s *Service) Get(ctx context.Context, id string) (*Inbound, error) {
	return s.repo.Find(ctx, id)
}

// List returns inbound views, optionally restricted to one node.
func (s *Service) List(ctx context.Context, nodeID string) ([]Inbound, error) {
	return s.repo.List(ctx, nodeID)
}

// resolveNode verifies an explicit node or resolves the only node of a
// single-node deployment.
func (s *Service) resolveNode(ctx context.Context, nodeID string) (string, error) {
	nodeID = strings.TrimSpace(nodeID)
	if nodeID == "" {
		return s.repo.SingleNodeID(ctx)
	}
	exists, err := s.repo.nodeExists(ctx, nodeID)
	if err != nil {
		return "", err
	}
	if !exists {
		return "", core.NewErrorf(core.ErrNotFound, "inbound.resolveNode", "node %q does not exist", nodeID)
	}
	return nodeID, nil
}

// acquire takes the short desired-write lease with bounded contention retry.
func (s *Service) acquire(ctx context.Context, nodeID, op string) (*coordination.Lease, error) {
	var lastErr error
	for attempt := 0; attempt < acquireAttempts; attempt++ {
		ownerID, err := coordination.NewProcessOwnerID("inbound-" + ulid.Make().String())
		if err != nil {
			return nil, err
		}
		lease, err := s.coord.Acquire(ctx, nodeID, coordination.OwnerDesiredWrite, ownerID, desiredWriteLeaseTTL)
		if err == nil {
			return lease, nil
		}
		if errors.Is(err, coordination.ErrNodeNotFound) {
			return nil, core.NewErrorf(core.ErrNotFound, op, "node %q does not exist", nodeID)
		}
		if !errors.Is(err, coordination.ErrLeaseHeld) {
			return nil, err
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(acquireWait):
		}
	}
	return nil, lastErr
}

func (s *Service) release(lease *coordination.Lease, op string) {
	if err := lease.Release(context.Background()); err != nil {
		s.logger.Debug("inbound lease release failed", slog.String("op", op),
			slog.String("error_class", errorClassName(err)))
	}
}

func validateTag(tag string) error {
	tag = strings.TrimSpace(tag)
	if tag == "" {
		return errors.New("tag is required")
	}
	if len(tag) > 64 {
		return errors.New("tag must be at most 64 bytes")
	}
	for _, char := range tag {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z',
			char >= '0' && char <= '9', char == '-', char == '_', char == '.':
		default:
			return errors.New("tag must contain only letters, digits, dot, dash or underscore")
		}
	}
	if tag == "api" {
		return errors.New("tag \"api\" is reserved for the management endpoint")
	}
	return nil
}

func validateProtocol(protocol core.Protocol) error {
	if protocol != core.ProtocolTrojan && protocol != core.ProtocolVLESS {
		return errors.New("protocol must be TROJAN or VLESS")
	}
	return nil
}

// validateAdvertisedPort validates the optional public port. A missing value
// means "not published"; it is never inferred from the listening port.
func validateAdvertisedPort(port *uint32) error {
	if port == nil {
		return nil
	}
	if *port == 0 {
		return errors.New("advertised_port must be between 1 and 65535")
	}
	return nil
}

func validateListener(address string, port uint32) error {
	address = strings.TrimSpace(address)
	if address == "" {
		return errors.New("listen_address is required")
	}
	ip := net.ParseIP(address)
	if ip == nil {
		return errors.New("listen_address must be an IP literal")
	}
	if ip.IsMulticast() || ip.IsUnspecified() && address != "0.0.0.0" && address != "::" {
		return errors.New("listen_address is not a usable listener address")
	}
	if port == 0 || port > 65535 {
		return errors.New("listen_port must be between 1 and 65535")
	}
	return nil
}

// errorClassName renders a safe error class for logs.
func errorClassName(err error) string {
	switch {
	case errors.Is(err, ErrRevisionConflict):
		return "REVISION_CONFLICT"
	case errors.Is(err, ErrInUse):
		return "INBOUND_IN_USE"
	case errors.Is(err, coordination.ErrLeaseHeld):
		return "LEASE_HELD"
	case errors.Is(err, coordination.ErrLeaseLost):
		return "LEASE_LOST"
	case errors.Is(err, coordination.ErrLeaseExpired):
		return "LEASE_EXPIRED"
	case errors.Is(err, coordination.ErrGenerationChanged):
		return "GENERATION_CHANGED"
	case errors.Is(err, core.ErrNotFound):
		return "NOT_FOUND"
	case errors.Is(err, core.ErrAlreadyExists):
		return "ALREADY_EXISTS"
	case errors.Is(err, core.ErrInvalidArgument):
		return "INVALID_ARGUMENT"
	case errors.Is(err, core.ErrDegraded):
		return "DEGRADED"
	}
	return "UNKNOWN"
}

// discardLogHandler drops every log record.
type discardLogHandler struct{}

func (discardLogHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardLogHandler) Handle(context.Context, slog.Record) error { return nil }
func (discardLogHandler) WithAttrs([]slog.Attr) slog.Handler        { return discardLogHandler{} }
func (discardLogHandler) WithGroup(string) slog.Handler             { return discardLogHandler{} }
