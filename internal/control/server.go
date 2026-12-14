package control

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"sync"
	"time"

	"netdock/internal/agentproto"
	"netdock/internal/audit"
)

const (
	maxAgentRequestBytes      = 1 << 20
	maxEnrollmentRequestBytes = 64 << 10
)

// AgentServerConfig wires the dedicated Agent mTLS listener.
type AgentServerConfig struct {
	CertFile   string
	KeyFile    string
	Enrollment *EnrollmentService
	Commands   *CommandService
	Nodes      *NodeService
	Traffic    *TrafficIngest
	Audits     *audit.Repository
	Logger     *slog.Logger
	Now        func() time.Time
}

// AgentServer serves only /agent/v1/* over mTLS. It is separate from the
// loopback management listener.
type AgentServer struct {
	cfg         AgentServerConfig
	tlsConfig   *tls.Config
	enrollLimit *enrollmentLimiter
	logger      *slog.Logger
	now         func() time.Time
}

// NewAgentServer builds the TLS configuration and handler.
func NewAgentServer(cfg AgentServerConfig) (*AgentServer, error) {
	if cfg.Enrollment == nil || cfg.Commands == nil || cfg.Nodes == nil {
		return nil, errors.New("control: Agent server requires enrollment, command and node services")
	}
	certificate, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
	if err != nil {
		return nil, errors.New("control: load Agent TLS server certificate")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	caPool := cfg.Enrollment.ca.Pool()
	return &AgentServer{
		cfg: cfg,
		tlsConfig: &tls.Config{
			Certificates:   []tls.Certificate{certificate},
			GetCertificate: rotatingCertificate(cfg.CertFile, cfg.KeyFile, certificate),
			MinVersion:     tls.VersionTLS13,
			ClientAuth:     tls.VerifyClientCertIfGiven,
			ClientCAs:      caPool,
		},
		enrollLimit: newEnrollmentLimiter(10, time.Minute),
		logger:      logger,
		now:         now,
	}, nil
}

// Keep the last working pair while the deployment replaces the leaf files.
func rotatingCertificate(certFile, keyFile string, initial tls.Certificate) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var mu sync.Mutex
	current := &initial
	var previous os.FileInfo
	return func(_ *tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		info, err := os.Stat(certFile)
		if err == nil && (previous == nil || !os.SameFile(info, previous) || info.ModTime() != previous.ModTime()) {
			if next, err := tls.LoadX509KeyPair(certFile, keyFile); err == nil {
				current = &next
				previous = info
			}
		}
		return current, nil
	}
}

// TLSConfig returns a copy of the listener configuration.
func (s *AgentServer) TLSConfig() *tls.Config { return s.tlsConfig.Clone() }

// Handler returns the fixed Agent routes.
func (s *AgentServer) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/agent/v1/enroll", s.enroll)
	mux.HandleFunc("/agent/v1/renew", s.renew)
	mux.HandleFunc("/agent/v1/poll", s.poll)
	mux.HandleFunc("/agent/v1/traffic", s.traffic)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (s *AgentServer) enroll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAgentError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "the method is not allowed")
		return
	}
	if !s.enrollLimit.Allow(remoteHost(r)) {
		writeAgentError(w, http.StatusTooManyRequests, "RATE_LIMITED", "too many enrollment attempts")
		return
	}
	var request agentproto.EnrollRequest
	if err := decodeAgentBody(w, r, maxEnrollmentRequestBytes, &request); err != nil {
		writeAgentError(w, http.StatusBadRequest, "INVALID_BODY", "the request body is invalid")
		return
	}
	bundle, err := s.cfg.Enrollment.Enroll(r.Context(), request.NodeID, request.Token, []byte(request.CSR))
	if err != nil {
		if errors.Is(err, ErrEnrollmentNotFound) {
			writeAgentError(w, http.StatusNotFound, "ENROLLMENT_NOT_FOUND", "the enrollment is not available")
			return
		}
		writeAgentError(w, http.StatusBadRequest, "ENROLLMENT_FAILED", "the enrollment could not be completed")
		return
	}
	s.audit(r, "agent.enroll", bundle.NodeID, map[string]any{
		"node_id": bundle.NodeID, "serial": bundle.Serial,
	})
	writeJSON(w, http.StatusOK, agentproto.CertificateBundle{
		CertificatePEM: bundle.CertificatePEM, CAPEM: bundle.CAPEM,
		Serial: bundle.Serial, NotAfterMs: bundle.NotAfterMs, NodeID: bundle.NodeID,
	})
}

func (s *AgentServer) renew(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAgentError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "the method is not allowed")
		return
	}
	identity, leaf, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	var request agentproto.RenewRequest
	if err := decodeAgentBody(w, r, maxEnrollmentRequestBytes, &request); err != nil {
		writeAgentError(w, http.StatusBadRequest, "INVALID_BODY", "the request body is invalid")
		return
	}
	bundle, err := s.cfg.Enrollment.Renew(r.Context(), identity.NodeID,
		SerialFromCertificate(leaf), []byte(request.CSR))
	if err != nil {
		writeAgentError(w, http.StatusBadRequest, "RENEWAL_FAILED", "the certificate could not be renewed")
		return
	}
	s.audit(r, "agent.certificate.renew", identity.NodeID, map[string]any{
		"node_id": identity.NodeID, "serial": bundle.Serial, "previous_serial": identity.Serial,
	})
	writeJSON(w, http.StatusOK, agentproto.CertificateBundle{
		CertificatePEM: bundle.CertificatePEM, CAPEM: bundle.CAPEM,
		Serial: bundle.Serial, NotAfterMs: bundle.NotAfterMs, NodeID: bundle.NodeID,
	})
}

func (s *AgentServer) poll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAgentError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "the method is not allowed")
		return
	}
	identity, _, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	var request agentproto.PollRequest
	if err := decodeAgentBody(w, r, maxAgentRequestBytes, &request); err != nil {
		writeAgentError(w, http.StatusBadRequest, "INVALID_BODY", "the request body is invalid")
		return
	}
	if request.NodeID != identity.NodeID {
		writeAgentError(w, http.StatusForbidden, "NODE_MISMATCH", "the request node does not match the client certificate")
		return
	}
	if request.LastResult != nil {
		if request.LastResult.NodeID != identity.NodeID {
			writeAgentError(w, http.StatusForbidden, "NODE_MISMATCH", "the result node does not match the client certificate")
			return
		}
		if _, err := s.cfg.Commands.RecordResult(r.Context(), identity.NodeID, *request.LastResult); err != nil {
			s.writeCommandError(w, err)
			return
		}
	}
	if err := s.cfg.Nodes.RecordHeartbeat(r.Context(), identity.NodeID,
		request.AgentVersion, request.Capabilities, request.Host); err != nil {
		if errors.Is(err, ErrAgentUnauthorized) {
			writeAgentError(w, http.StatusForbidden, "NODE_UNAUTHORIZED", "the node is not authorized")
			return
		}
		writeAgentError(w, http.StatusInternalServerError, "INTERNAL", "the heartbeat could not be recorded")
		return
	}
	if _, err := s.cfg.Enrollment.db.ExecContext(r.Context(), `
		UPDATE agent_state SET last_seen_at_ms = ?, last_fencing_token = MAX(last_fencing_token, ?)
		WHERE node_id = ?`, s.now().UnixMilli(), request.LastFencingToken, identity.NodeID); err != nil {
		writeAgentError(w, http.StatusInternalServerError, "INTERNAL", "the Agent state could not be updated")
		return
	}
	command, err := s.cfg.Commands.Lease(r.Context(), identity.NodeID, 25*time.Second)
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		writeAgentError(w, http.StatusInternalServerError, "INTERNAL", "a command could not be leased")
		return
	}
	response := agentproto.PollResponse{ServerTimeMs: s.now().UnixMilli()}
	if command != nil {
		response.Command = &agentproto.Command{
			ID: command.ID, NodeID: command.NodeID, Type: command.Type,
			PayloadSchemaVersion: command.PayloadSchemaVersion, Generation: command.Generation,
			FencingToken: command.FencingToken, DeadlineMs: command.DeadlineMs,
			Payload: command.Payload, PayloadSHA256: command.PayloadSHA256,
		}
	}
	if request.LastResult != nil {
		response.ResultAcceptedID = request.LastResult.CommandID
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *AgentServer) traffic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeAgentError(w, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "the method is not allowed")
		return
	}
	if s.cfg.Traffic == nil {
		writeAgentError(w, http.StatusServiceUnavailable, "TRAFFIC_UNAVAILABLE",
			"traffic ingestion is not configured")
		return
	}
	identity, _, ok := s.authenticate(w, r)
	if !ok {
		return
	}
	var request agentproto.TrafficUploadRequest
	if err := decodeAgentBody(w, r, agentproto.MaxTrafficBatchBytes, &request); err != nil {
		writeAgentError(w, http.StatusBadRequest, "INVALID_BODY", "the request body is invalid")
		return
	}
	if request.NodeID != identity.NodeID {
		writeAgentError(w, http.StatusForbidden, "NODE_MISMATCH", "the request node does not match the client certificate")
		return
	}
	response, err := s.cfg.Traffic.Ingest(r.Context(), identity.NodeID, request.Batches)
	if err != nil {
		switch {
		case errors.Is(err, ErrStaleTrafficBatch):
			writeAgentError(w, http.StatusConflict, "STALE_BATCH", "the traffic batch is stale or out of order")
		case errors.Is(err, ErrTrafficDigest):
			writeAgentError(w, http.StatusBadRequest, "BATCH_DIGEST_MISMATCH", "the traffic batch digest is invalid")
		case errors.Is(err, ErrTrafficBatchSize):
			writeAgentError(w, http.StatusBadRequest, "INVALID_BATCH", "the traffic batch is invalid")
		default:
			writeAgentError(w, http.StatusInternalServerError, "INTERNAL", "the traffic batch could not be applied")
		}
		return
	}
	writeJSON(w, http.StatusOK, response)
}

func (s *AgentServer) authenticate(w http.ResponseWriter, r *http.Request) (*AgentIdentity, *x509.Certificate, bool) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 || len(r.TLS.VerifiedChains) == 0 {
		writeAgentError(w, http.StatusUnauthorized, "UNAUTHORIZED", "a verified client certificate is required")
		return nil, nil, false
	}
	leaf := r.TLS.PeerCertificates[0]
	nodeID, err := NodeIDFromCertificate(leaf)
	if err != nil {
		writeAgentError(w, http.StatusUnauthorized, "UNAUTHORIZED", "the client certificate is not a node identity")
		return nil, nil, false
	}
	identity, err := s.cfg.Enrollment.Authenticate(r.Context(), SerialFromCertificate(leaf))
	if err != nil || identity.NodeID != nodeID {
		writeAgentError(w, http.StatusUnauthorized, "UNAUTHORIZED", "the client certificate is not authorized")
		return nil, nil, false
	}
	return identity, leaf, true
}

func (s *AgentServer) writeCommandError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrCommandNotFound):
		writeAgentError(w, http.StatusNotFound, "COMMAND_NOT_FOUND", "the command does not exist")
	case errors.Is(err, ErrCommandNodeMismatch):
		writeAgentError(w, http.StatusForbidden, "NODE_MISMATCH", "the command belongs to another node")
	case errors.Is(err, ErrCommandTerminal):
		writeAgentError(w, http.StatusConflict, "COMMAND_TERMINAL", "a different terminal result is already recorded")
	case errors.Is(err, ErrCommandState):
		writeAgentError(w, http.StatusConflict, "COMMAND_STATE", "the command does not accept a result")
	default:
		writeAgentError(w, http.StatusBadRequest, "INVALID_RESULT", "the command result is invalid")
	}
}

func (s *AgentServer) audit(r *http.Request, action, nodeID string, details map[string]any) {
	if s.cfg.Audits == nil {
		return
	}
	event := audit.NewEvent(action, "agent", audit.OutcomeSuccess)
	event.ActorType = audit.ActorSystem
	event.ResourceID = nodeID
	event.RequestID = r.Header.Get("X-Request-ID")
	event.Details = details
	if err := s.cfg.Audits.Append(r.Context(), event); err != nil {
		s.logger.Warn("agent audit append failed", slog.String("action", action))
	}
}

func decodeAgentBody(w http.ResponseWriter, r *http.Request, limit int64, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return errors.New("trailing data")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeAgentError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, agentproto.ErrorEnvelope{Error: agentproto.AgentError{Code: code, Message: message}})
}

func remoteHost(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

type enrollmentLimiter struct {
	mu      sync.Mutex
	max     int
	window  time.Duration
	maxKeys int
	buckets map[string]enrollmentBucket
}

type enrollmentBucket struct {
	start time.Time
	count int
}

func newEnrollmentLimiter(max int, window time.Duration) *enrollmentLimiter {
	return &enrollmentLimiter{max: max, window: window, maxKeys: 10000,
		buckets: map[string]enrollmentBucket{}}
}

func (l *enrollmentLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if len(l.buckets) >= l.maxKeys {
		for existing, value := range l.buckets {
			if now.Sub(value.start) >= l.window {
				delete(l.buckets, existing)
			}
		}
		if len(l.buckets) >= l.maxKeys {
			for existing := range l.buckets {
				delete(l.buckets, existing)
				break
			}
		}
	}
	bucket := l.buckets[key]
	if now.Sub(bucket.start) >= l.window {
		l.buckets[key] = enrollmentBucket{start: now, count: 1}
		return true
	}
	if bucket.count >= l.max {
		return false
	}
	bucket.count++
	l.buckets[key] = bucket
	return true
}
