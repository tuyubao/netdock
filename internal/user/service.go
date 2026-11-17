package user

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/audit"
	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// MutationGate refuses desired-state and runtime user mutations on a node
// whose latest deployment is DEGRADED. It is implemented by the deployment
// repository; the user package only depends on this small interface.
//
// Callers invoke it while holding the node mutation lease, so the observation
// cannot race a deployment transition.
type MutationGate interface {
	AssertNodeMutable(ctx context.Context, nodeID string) error
}

// Service is the desired-state write path of the user package.
//
// Every method takes a short DESIRED_WRITE lease and, inside one IMMEDIATE
// transaction, applies the business change, bumps the node's desired
// generation exactly once and queues the runtime operation. The lease
// serializes concurrent desired writes of the same node; the operation queue
// is drained by the OperationWorker.
type Service struct {
	db     *sql.DB
	repo   *Repository
	coord  *coordination.Coordinator
	gate   MutationGate
	audits *audit.Repository
	logger *slog.Logger
}

// ServiceConfig configures a Service. Audits may be nil when audit recording
// is not wired yet; Logger may be nil and then discards.
type ServiceConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Repo is the repository.
	Repo *Repository
	// Coordinator is the node mutation coordinator.
	Coordinator *coordination.Coordinator
	// Gate refuses mutations while the latest deployment is DEGRADED. It is
	// required: a nil gate would silently disable that protection.
	Gate MutationGate
	// Audits receives the audit events of the service.
	Audits *audit.Repository
	// Logger receives operation events without credential material.
	Logger *slog.Logger
}

// NewService returns a Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewService", "database is required")
	}
	if cfg.Repo == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewService", "repository is required")
	}
	if cfg.Coordinator == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewService", "coordinator is required")
	}
	if cfg.Gate == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "user.NewService", "deployment mutation gate is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(discardLogHandler{})
	}
	return &Service{db: cfg.DB, repo: cfg.Repo, coord: cfg.Coordinator, gate: cfg.Gate, audits: cfg.Audits, logger: logger}, nil
}

// CreateRequest asks the service to create a user with one credential.
type CreateRequest struct {
	// NodeID is the node the inbound belongs to.
	NodeID string
	// InboundID is the inbound the credential belongs to.
	InboundID string
	// DisplayName is the human readable user name.
	DisplayName string
	// Protocol is the credential protocol; it must match the inbound.
	Protocol core.Protocol
	// Secret is the credential secret. It is encrypted before it is stored
	// and never logged.
	Secret string
	// IdempotencyKey deduplicates the request: a replayed key returns the
	// original operation without changing anything.
	IdempotencyKey string
}

// Create creates a user and queues the ADD operation. The user is ACTIVE in
// the desired state immediately; the credential's sync state tracks the
// convergence to the runtime.
func (s *Service) Create(ctx context.Context, req CreateRequest) (*Operation, error) {
	const op = "user.Service.Create"
	if err := validateCreate(req); err != nil {
		return nil, err
	}

	lease, err := s.acquire(ctx, req.NodeID, op)
	if err != nil {
		return nil, err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, req.NodeID); err != nil {
		return nil, err
	}

	user := &User{ID: ulid.Make().String(), DisplayName: req.DisplayName, Status: userStatusActive}
	cred := &Credential{
		ID:             ulid.Make().String(),
		UserID:         user.ID,
		InboundID:      req.InboundID,
		Protocol:       req.Protocol,
		RuntimeKey:     namespacePrefix + ulid.Make().String(),
		DesiredPresent: true,
		Assigned:       true,
		SyncState:      SyncPending,
		Verified:       VerifiedUnknown,
	}
	var operation *Operation
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := s.repo.generationTx(ctx, tx, req.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}

		existing, err := s.repo.findOperationByIdempotencyKeyTx(ctx, tx, req.IdempotencyKey)
		if err != nil {
			return err
		}
		if existing != nil {
			operation = existing
			return nil
		}

		inbound, err := s.repo.findInboundTx(ctx, tx, req.InboundID)
		if err != nil {
			return err
		}
		if inbound.NodeID != req.NodeID {
			return core.NewErrorf(core.ErrNotFound, op, "inbound %q does not belong to node %q", req.InboundID, req.NodeID)
		}
		if inbound.Protocol != req.Protocol {
			return core.NewErrorf(core.ErrInvalidArgument, op,
				"inbound %q serves %s, the credential is %s", inbound.Tag, inbound.Protocol, req.Protocol)
		}

		newGeneration, err := s.repo.bumpGenerationTx(ctx, tx, req.NodeID)
		if err != nil {
			return err
		}
		if err := s.repo.insertUserTx(ctx, tx, user); err != nil {
			return err
		}
		if err := s.repo.insertCredentialTx(ctx, tx, cred, []byte(req.Secret), newGeneration); err != nil {
			return err
		}
		operation = &Operation{
			ID:               ulid.Make().String(),
			NodeID:           req.NodeID,
			CredentialID:     cred.ID,
			RuntimeKey:       cred.RuntimeKey,
			Kind:             OperationKindAdd,
			TargetGeneration: newGeneration,
			IdempotencyKey:   req.IdempotencyKey,
		}
		return s.repo.insertOperationTx(ctx, tx, operation)
	})
	if err != nil {
		s.logger.Warn("user create failed",
			slog.String("node_id", req.NodeID),
			slog.String("error_class", errorClassName(err)))
		return nil, err
	}
	s.audit(ctx, audit.OutcomeSuccess, "user.create", user.ID, map[string]any{
		"node_id": req.NodeID, "inbound_id": req.InboundID, "operation_id": operation.ID,
	})
	s.logger.Info("user created",
		slog.String("node_id", req.NodeID),
		slog.String("user_id", user.ID),
		slog.String("operation_id", operation.ID),
		slog.Int64("generation", operation.TargetGeneration))
	return operation, nil
}

// ReplaceInbounds declaratively replaces a user's desired inbound bindings
// on one node. All changes share one desired generation so the checkpoint
// worker observes one coherent target configuration.
func (s *Service) ReplaceInbounds(ctx context.Context, userID, nodeID string, inboundIDs []string) ([]*Operation, error) {
	const op = "user.Service.ReplaceInbounds"
	userID, nodeID = strings.TrimSpace(userID), strings.TrimSpace(nodeID)
	if userID == "" || nodeID == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "user_id and node_id are required")
	}
	requested := make(map[string]struct{}, len(inboundIDs))
	for _, inboundID := range inboundIDs {
		inboundID = strings.TrimSpace(inboundID)
		if inboundID == "" {
			return nil, core.NewError(core.ErrInvalidArgument, op, "inbound_ids must not contain an empty id")
		}
		requested[inboundID] = struct{}{}
	}

	lease, err := s.acquire(ctx, nodeID, op)
	if err != nil {
		return nil, err
	}
	defer s.release(lease, op)
	if err := s.gate.AssertNodeMutable(ctx, nodeID); err != nil {
		return nil, err
	}

	var operations []*Operation
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		user, err := s.repo.findUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if user.Status == userStatusRevoked || user.Status == userStatusRevoking {
			return core.NewErrorf(ErrStateTransition, op, "user %q cannot change bindings in status %s", userID, user.Status)
		}
		activate := user.Status == userStatusActive
		inbounds := make(map[string]*Inbound, len(requested))
		for inboundID := range requested {
			inbound, err := s.repo.findInboundTx(ctx, tx, inboundID)
			if err != nil {
				return err
			}
			if inbound.NodeID != nodeID {
				return core.NewErrorf(core.ErrNotFound, op, "inbound %q does not belong to node %q", inboundID, nodeID)
			}
			inbounds[inboundID] = inbound
		}
		credentials, err := s.repo.findCredentialsByUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		credentialNodes, err := s.credentialNodesTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		byInbound := make(map[string]*Credential)
		var changed []*Credential
		for _, credential := range credentials {
			if credentialNodes[credential.ID] != nodeID {
				continue
			}
			byInbound[credential.InboundID] = credential
			_, want := requested[credential.InboundID]
			if credential.Assigned != want {
				changed = append(changed, credential)
			}
		}
		for inboundID := range requested {
			if _, exists := byInbound[inboundID]; !exists {
				changed = append(changed, &Credential{InboundID: inboundID})
			}
		}
		if len(changed) == 0 {
			return nil
		}
		generation, err := s.repo.generationTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		generation, err = s.repo.bumpGenerationTx(ctx, tx, nodeID)
		if err != nil {
			return err
		}
		for _, credential := range changed {
			_, want := requested[credential.InboundID]
			present := want && activate
			if credential.ID == "" {
				inbound := inbounds[credential.InboundID]
				secret, err := randomProxyCredential(inbound.Protocol)
				if err != nil {
					return err
				}
				credential = &Credential{ID: ulid.Make().String(), UserID: userID, InboundID: inbound.ID,
					Protocol: inbound.Protocol, RuntimeKey: namespacePrefix + ulid.Make().String(), DesiredPresent: present, Assigned: true,
					SyncState: SyncPending, Verified: VerifiedUnknown}
				if err := s.repo.insertCredentialTx(ctx, tx, credential, []byte(secret), generation); err != nil {
					return err
				}
			} else if err := s.repo.setCredentialAssignmentTx(ctx, tx, credential.ID, want, present, generation); err != nil {
				return err
			}
			kind := OperationKindRemove
			if present {
				kind = OperationKindAdd
			}
			operation := &Operation{ID: ulid.Make().String(), NodeID: nodeID, CredentialID: credential.ID,
				RuntimeKey: credential.RuntimeKey, Kind: kind, TargetGeneration: generation, IdempotencyKey: ulid.Make().String()}
			if err := s.repo.insertOperationTx(ctx, tx, operation); err != nil {
				return err
			}
			operations = append(operations, operation)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(operations) > 0 {
		s.audit(ctx, audit.OutcomeSuccess, "user.replace_inbounds", userID, map[string]any{
			"node_id": nodeID, "operation_count": len(operations),
		})
	}
	return operations, nil
}

func randomProxyCredential(protocol core.Protocol) (string, error) {
	if protocol == core.ProtocolVLESS {
		var raw [16]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", core.NewErrorf(core.ErrInternal, "user.randomProxyCredential", "generate credential: %v", err)
		}
		raw[6], raw[8] = (raw[6]&0x0f)|0x40, (raw[8]&0x3f)|0x80
		encoded := hex.EncodeToString(raw[:])
		return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32], nil
	}
	var raw [24]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", core.NewErrorf(core.ErrInternal, "user.randomProxyCredential", "generate credential: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// Suspend removes the user's credentials from the desired runtime
// (REJECT_NEW semantics) and queues one REMOVE operation per credential.
func (s *Service) Suspend(ctx context.Context, userID string) ([]*Operation, error) {
	return s.changeDesiredPresence(ctx, userID, false, userStatusSuspended, OperationKindRemove, "")
}

// Resume puts the user's credentials back into the desired runtime and
// queues one ADD operation per credential.
func (s *Service) Resume(ctx context.Context, userID string) ([]*Operation, error) {
	return s.changeDesiredPresence(ctx, userID, true, userStatusActive, OperationKindAdd, "")
}

// Revoke removes the user's credentials with the chosen removal policy and
// queues one REMOVE operation per credential.
//
// REJECT_NEW uses HandlerService and keeps existing authenticated streams.
// RESTART_CORE_DROP_ALL first checkpoints the recovery configuration without
// the user, then performs a controlled whole-core restart; it drops every
// connection on the node, not only the target user's, and is audited with
// the requested mode.
func (s *Service) Revoke(ctx context.Context, userID string, mode RevokeMode) ([]*Operation, error) {
	const op = "user.Service.Revoke"
	if mode != RevokeRejectNew && mode != RevokeDropAll {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "unknown revoke mode %q", mode)
	}
	operations, err := s.changeDesiredPresence(ctx, userID, false, userStatusRevoking, OperationKindRemove, mode)
	if err != nil {
		return nil, err
	}
	s.audit(ctx, audit.OutcomeSuccess, "user.revoke", userID, map[string]any{
		"user_id": userID, "result": string(mode),
	})
	return operations, nil
}

// Rotate replaces the secret of every credential of the user and queues one
// REPLACE operation per credential. The checkpoint carries the new material
// before the runtime is touched.
func (s *Service) Rotate(ctx context.Context, userID, secret string) ([]*Operation, error) {
	const op = "user.Service.Rotate"
	if strings.TrimSpace(secret) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, op, "secret is required")
	}

	nodeIDs, err := s.nodesForUser(ctx, userID, op)
	if err != nil {
		return nil, err
	}
	leases, err := s.acquireNodes(ctx, nodeIDs, op)
	if err != nil {
		return nil, err
	}
	defer s.releaseNodes(leases, op)

	var operations []*Operation
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		credentials, err := s.repo.findCredentialsByUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		assigned := credentials[:0]
		for _, credential := range credentials {
			if credential.Assigned {
				assigned = append(assigned, credential)
			}
		}
		credentials = assigned
		if len(credentials) == 0 {
			return core.NewErrorf(core.ErrNotFound, op, "user %q has no assigned credentials", userID)
		}
		credentialNodes, err := s.credentialNodesTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		generations, err := s.bumpNodeGenerationsTx(ctx, tx, nodeIDs, leases)
		if err != nil {
			return err
		}
		for _, cred := range credentials {
			nodeID := credentialNodes[cred.ID]
			newGeneration := generations[nodeID]
			if err := s.repo.updateCredentialSecretTx(ctx, tx, cred.ID, []byte(secret), newGeneration); err != nil {
				return err
			}
			operation := &Operation{
				ID:               ulid.Make().String(),
				NodeID:           nodeID,
				CredentialID:     cred.ID,
				RuntimeKey:       cred.RuntimeKey,
				Kind:             OperationKindReplace,
				TargetGeneration: newGeneration,
				IdempotencyKey:   ulid.Make().String(),
			}
			if err := s.repo.insertOperationTx(ctx, tx, operation); err != nil {
				return err
			}
			operations = append(operations, operation)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.logger.Info("user credentials rotated",
		slog.String("user_id", userID),
		slog.Int64("generation", operations[0].TargetGeneration),
		slog.Int("operations", len(operations)))
	return operations, nil
}

// changeDesiredPresence flips desired_present of every credential of a user,
// moves the business state and queues the matching operations.
func (s *Service) changeDesiredPresence(ctx context.Context, userID string, present bool, newStatus string, kind OperationKind, revokeMode RevokeMode) ([]*Operation, error) {
	const op = "user.Service.changeDesiredPresence"
	if kind == "" {
		return nil, core.NewError(core.ErrInternal, op, "the operation kind is missing")
	}

	nodeIDs, err := s.nodesForUser(ctx, userID, op)
	if err != nil {
		return nil, err
	}
	leases, err := s.acquireNodes(ctx, nodeIDs, op)
	if err != nil {
		return nil, err
	}
	defer s.releaseNodes(leases, op)

	var operations []*Operation
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		user, err := s.repo.findUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		if user.Status == newStatus {
			return core.NewErrorf(ErrStateTransition, op,
				"user %q already has status %s", userID, newStatus)
		}
		credentials, err := s.repo.findCredentialsByUserTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		assigned := credentials[:0]
		for _, credential := range credentials {
			if credential.Assigned {
				assigned = append(assigned, credential)
			}
		}
		credentials = assigned
		if len(credentials) == 0 {
			return core.NewErrorf(core.ErrNotFound, op, "user %q has no assigned credentials", userID)
		}
		credentialNodes, err := s.credentialNodesTx(ctx, tx, userID)
		if err != nil {
			return err
		}
		generations, err := s.bumpNodeGenerationsTx(ctx, tx, nodeIDs, leases)
		if err != nil {
			return err
		}
		if err := s.repo.updateUserStatusTx(ctx, tx, userID, newStatus); err != nil {
			return err
		}
		for _, cred := range credentials {
			nodeID := credentialNodes[cred.ID]
			newGeneration := generations[nodeID]
			if err := s.repo.setCredentialDesiredTx(ctx, tx, cred.ID, present, newGeneration); err != nil {
				return err
			}
			operation := &Operation{
				ID:               ulid.Make().String(),
				NodeID:           nodeID,
				CredentialID:     cred.ID,
				RuntimeKey:       cred.RuntimeKey,
				Kind:             kind,
				RevokeMode:       revokeMode,
				TargetGeneration: newGeneration,
				IdempotencyKey:   ulid.Make().String(),
			}
			if err := s.repo.insertOperationTx(ctx, tx, operation); err != nil {
				return err
			}
			operations = append(operations, operation)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return operations, nil
}

func (s *Service) nodesForUser(ctx context.Context, userID, op string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT ib.node_id FROM user_credentials c
		JOIN inbounds ib ON ib.id=c.inbound_id WHERE c.user_id=? AND c.assigned=1 ORDER BY ib.node_id`, userID)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "resolve user nodes: %v", err)
	}
	defer rows.Close()
	var nodes []string
	for rows.Next() {
		var node string
		if err := rows.Scan(&node); err != nil {
			return nil, err
		}
		nodes = append(nodes, node)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, core.NewErrorf(core.ErrNotFound, op, "user %q has no credentials", userID)
	}
	return nodes, nil
}

func (s *Service) acquireNodes(ctx context.Context, nodeIDs []string, op string) (map[string]*coordination.Lease, error) {
	sorted := append([]string(nil), nodeIDs...)
	sort.Strings(sorted)
	leases := make(map[string]*coordination.Lease, len(sorted))
	for _, nodeID := range sorted {
		lease, err := s.acquire(ctx, nodeID, op)
		if err != nil {
			s.releaseNodes(leases, op)
			return nil, err
		}
		if err := s.gate.AssertNodeMutable(ctx, nodeID); err != nil {
			s.release(lease, op)
			s.releaseNodes(leases, op)
			return nil, err
		}
		leases[nodeID] = lease
	}
	return leases, nil
}

func (s *Service) releaseNodes(leases map[string]*coordination.Lease, op string) {
	for _, lease := range leases {
		s.release(lease, op)
	}
}

func (s *Service) credentialNodesTx(ctx context.Context, tx *sql.Tx, userID string) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT c.id, ib.node_id FROM user_credentials c
		JOIN inbounds ib ON ib.id=c.inbound_id WHERE c.user_id=?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var credentialID, nodeID string
		if err := rows.Scan(&credentialID, &nodeID); err != nil {
			return nil, err
		}
		out[credentialID] = nodeID
	}
	return out, rows.Err()
}

func (s *Service) bumpNodeGenerationsTx(ctx context.Context, tx *sql.Tx, nodeIDs []string, leases map[string]*coordination.Lease) (map[string]int64, error) {
	out := make(map[string]int64, len(nodeIDs))
	for _, nodeID := range nodeIDs {
		generation, err := s.repo.generationTx(ctx, tx, nodeID)
		if err != nil {
			return nil, err
		}
		if err := leases[nodeID].AssertCurrent(tx, generation); err != nil {
			return nil, err
		}
		generation, err = s.repo.bumpGenerationTx(ctx, tx, nodeID)
		if err != nil {
			return nil, err
		}
		out[nodeID] = generation
	}
	return out, nil
}

// acquire takes the short DESIRED_WRITE lease for a node. A concurrent
// desired write of the same node is waited for briefly: the lease is short,
// so the contention resolves in milliseconds. An unknown node is normalized
// to the core vocabulary.
func (s *Service) acquire(ctx context.Context, nodeID, op string) (*coordination.Lease, error) {
	const contentionAttempts = 10
	const contentionWait = 100 * time.Millisecond

	var lastErr error
	for attempt := 0; attempt < contentionAttempts; attempt++ {
		lease, err := s.coord.Acquire(ctx, nodeID, coordination.OwnerDesiredWrite, "svc-"+ulid.Make().String(), desiredWriteLeaseTTL)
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
		case <-time.After(contentionWait):
		}
	}
	return nil, lastErr
}

// release releases a lease and logs the loss at debug level.
func (s *Service) release(lease *coordination.Lease, op string) {
	if err := lease.Release(context.Background()); err != nil {
		s.logger.Debug("desired write lease release failed", slog.String("op", op), slog.String("class", errorClassName(err)))
	}
}

// audit appends an audit event when the audit repository is wired.
func (s *Service) audit(ctx context.Context, outcome audit.Outcome, action, resourceID string, details map[string]any) {
	if s.audits == nil {
		return
	}
	event := audit.NewEvent(action, "user", outcome)
	event.ActorType = audit.ActorSystem
	event.ResourceID = resourceID
	event.Details = details
	if err := s.audits.Append(ctx, event); err != nil {
		s.logger.Warn("audit append failed", slog.String("action", action), slog.String("class", errorClassName(err)))
	}
}

// validateCreate checks the request before any lease is taken.
func validateCreate(req CreateRequest) error {
	const op = "user.Service.Create"
	if strings.TrimSpace(req.NodeID) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "node id is required")
	}
	if strings.TrimSpace(req.InboundID) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "inbound id is required")
	}
	if strings.TrimSpace(req.DisplayName) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "display name is required")
	}
	if strings.TrimSpace(req.Secret) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "secret is required")
	}
	if strings.TrimSpace(req.IdempotencyKey) == "" {
		return core.NewError(core.ErrInvalidArgument, op, "idempotency key is required")
	}
	if req.Protocol != core.ProtocolTrojan && req.Protocol != core.ProtocolVLESS {
		return core.NewErrorf(core.ErrInvalidArgument, op, "unsupported protocol %q", req.Protocol)
	}
	return nil
}

// errorClassName renders the class of an error for logging; it never
// carries the detail, which may quote sensitive material.
func errorClassName(err error) string {
	switch {
	case errors.Is(err, coordination.ErrLeaseLost):
		return "LEASE_LOST"
	case errors.Is(err, coordination.ErrLeaseExpired):
		return "LEASE_EXPIRED"
	case errors.Is(err, coordination.ErrGenerationChanged):
		return "GENERATION_CHANGED"
	case errors.Is(err, coordination.ErrBusy):
		return "DATABASE_BUSY"
	case errors.Is(err, core.ErrNotFound):
		return "NOT_FOUND"
	case errors.Is(err, core.ErrAlreadyExists):
		return "ALREADY_EXISTS"
	case errors.Is(err, core.ErrInvalidArgument):
		return "INVALID_ARGUMENT"
	case errors.Is(err, ErrStateTransition):
		return "STATE_TRANSITION"
	}
	if class := core.ClassOf(err); class != nil {
		return class.Error()
	}
	return "UNKNOWN"
}
