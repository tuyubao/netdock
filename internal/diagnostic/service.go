package diagnostic

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/oklog/ulid/v2"

	"netdock/internal/core"
)

// StatsProbe reaches the fixed Xray management API. It never accepts an
// endpoint from a request.
type StatsProbe interface {
	Probe(ctx context.Context) error
}

// ServiceConfig wires diagnostics.
type ServiceConfig struct {
	DB          *sql.DB
	Stats       StatsProbe
	Resolver    *net.Resolver
	Dialer      *net.Dialer
	Timeout     time.Duration
	Concurrency int
	// RootCAs optionally overrides the trust store. Production leaves it nil
	// (system roots); isolated tests inject a throwaway CA.
	RootCAs *x509.CertPool
	Now     func() time.Time
}

// Service runs and persists fixed diagnostics.
type Service struct {
	db       *sql.DB
	stats    StatsProbe
	resolver *net.Resolver
	dialer   *net.Dialer
	timeout  time.Duration
	sem      chan struct{}
	rootCAs  *x509.CertPool
	now      func() time.Time
}

// NewService returns a diagnostic service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "diagnostic.NewService", "database is required")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	concurrency := cfg.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	dialer := cfg.Dialer
	if dialer == nil {
		dialer = &net.Dialer{Timeout: timeout}
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Service{db: cfg.DB, stats: cfg.Stats, resolver: resolver, dialer: dialer,
		timeout: timeout, sem: make(chan struct{}, concurrency), rootCAs: cfg.RootCAs, now: now}, nil
}

type nodeTarget struct {
	ID, Name, Host string
}

type inboundTarget struct {
	ID, NodeID, Tag, Protocol, ListenAddress string
	Enabled                                  bool
	ListenPort, AdvertisedPort               *uint32
	ServerName                               string
	ALPN                                     []string
}

type tlsDocument struct {
	ServerName string   `json:"serverName"`
	ALPN       []string `json:"alpn"`
}

func (s *Service) loadNode(ctx context.Context, nodeID string) (*nodeTarget, error) {
	var target nodeTarget
	var host sql.NullString
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, advertised_host FROM nodes WHERE id = ?`, nodeID).Scan(
		&target.ID, &target.Name, &host)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewError(core.ErrNotFound, "diagnostic.Service.loadNode", "node does not exist")
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "diagnostic.Service.loadNode", "read node: %v", err)
	}
	if host.Valid {
		target.Host = host.String
	}
	return &target, nil
}

func (s *Service) loadInbound(ctx context.Context, inboundID string) (*inboundTarget, error) {
	var (
		target     inboundTarget
		advertised sql.NullInt64
		listenPort int64
		enabled    int
		tlsRaw     []byte
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, listen_address, listen_port,
		       advertised_port, tls_json
		FROM inbounds WHERE id = ?`, inboundID).Scan(&target.ID, &target.NodeID, &target.Tag,
		&target.Protocol, &enabled, &target.ListenAddress, &listenPort, &advertised, &tlsRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewError(core.ErrNotFound, "diagnostic.Service.loadInbound", "inbound does not exist")
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "diagnostic.Service.loadInbound", "read inbound: %v", err)
	}
	target.Enabled = enabled == 1
	port := uint32(listenPort)
	target.ListenPort = &port
	if advertised.Valid {
		value := uint32(advertised.Int64)
		target.AdvertisedPort = &value
	}
	var parsed tlsDocument
	if err := json.Unmarshal(tlsRaw, &parsed); err == nil {
		target.ServerName = strings.TrimSpace(parsed.ServerName)
		target.ALPN = append([]string(nil), parsed.ALPN...)
		sort.Strings(target.ALPN)
	}
	return &target, nil
}

// Targets lists every node and inbound the administrator may diagnose.
func (s *Service) Targets(ctx context.Context) ([]Target, error) {
	const op = "diagnostic.Service.Targets"
	nodes, err := s.db.QueryContext(ctx, `
		SELECT id, name, COALESCE(advertised_host, '') FROM nodes ORDER BY name ASC`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read nodes: %v", err)
	}
	targets := []Target{}
	byNode := map[string]int{}
	for nodes.Next() {
		var item Target
		if err := nodes.Scan(&item.NodeID, &item.NodeName, &item.AdvertisedHost); err != nil {
			nodes.Close()
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan node: %v", err)
		}
		byNode[item.NodeID] = len(targets)
		targets = append(targets, item)
	}
	if err := nodes.Close(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "close nodes: %v", err)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, node_id, tag, protocol, enabled, advertised_port, tls_json
		FROM inbounds ORDER BY node_id ASC, tag ASC`)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var (
			item       Target
			enabled    int
			advertised sql.NullInt64
			tlsRaw     []byte
		)
		if err := rows.Scan(&item.InboundID, &item.NodeID, &item.InboundTag, &item.Protocol,
			&enabled, &advertised, &tlsRaw); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan inbound: %v", err)
		}
		item.Enabled = enabled == 1
		if advertised.Valid {
			port := uint32(advertised.Int64)
			item.AdvertisedPort = &port
		}
		var parsed tlsDocument
		if err := json.Unmarshal(tlsRaw, &parsed); err == nil {
			item.ServerName = strings.TrimSpace(parsed.ServerName)
		}
		if index, ok := byNode[item.NodeID]; ok {
			item.NodeName = targets[index].NodeName
			item.AdvertisedHost = targets[index].AdvertisedHost
		}
		targets = append(targets, item)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read inbounds: %v", err)
	}
	return targets, nil
}

// Run executes one fixed action against one controlled target and persists a
// normalized result.
func (s *Service) Run(ctx context.Context, actorID, nodeID, inboundID string, kind Kind) (*Run, error) {
	const op = "diagnostic.Service.Run"
	if _, err := ParseKind(string(kind)); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	node, err := s.loadNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	var inbound *inboundTarget
	if inboundID != "" {
		inbound, err = s.loadInbound(ctx, inboundID)
		if err != nil {
			return nil, err
		}
		if inbound.NodeID != nodeID {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrInvalidTarget)
		}
	}
	switch kind {
	case KindDNSResolve:
		if node.Host == "" {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrTargetUnavailable)
		}
	case KindTCPConnect, KindTLSHandshake:
		if inbound == nil || inbound.AdvertisedPort == nil || node.Host == "" {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrTargetUnavailable)
		}
	case KindProtocolCanary:
		if inbound == nil || !inbound.Enabled || inbound.ListenPort == nil {
			return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", ErrTargetUnavailable)
		}
	}
	select {
	case s.sem <- struct{}{}:
		defer func() { <-s.sem }()
	default:
		return nil, ErrBusy
	}
	run := &Run{ID: ulid.Make().String(), ActorAdminID: actorID, NodeID: nodeID,
		InboundID: inboundID, Kind: kind, StartedAtMs: s.now().UnixMilli()}
	runCtx, cancel := context.WithTimeout(ctx, s.timeout)
	defer cancel()
	result := s.execute(runCtx, node, inbound, kind)
	run.Results = []CheckResult{result}
	run.FinishedAtMs = s.now().UnixMilli()
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		run.State = RunTimedOut
		run.ErrorCode = "TIMEOUT"
	case result.OK:
		run.State = RunSucceeded
	default:
		run.State = RunFailed
		run.ErrorCode = result.Code
	}
	if err := s.insert(ctx, run); err != nil {
		return nil, err
	}
	return run, nil
}

func (s *Service) execute(ctx context.Context, node *nodeTarget, inbound *inboundTarget, kind Kind) CheckResult {
	start := time.Now()
	result := CheckResult{Name: string(kind)}
	finish := func(ok bool, code, detail string) CheckResult {
		result.OK = ok
		result.Code = code
		result.Detail = detail
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}
	switch kind {
	case KindDNSResolve:
		addresses, err := s.resolver.LookupHost(ctx, node.Host)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return finish(false, "DNS_TIMEOUT", "DNS lookup exceeded the diagnostic deadline")
			}
			var dnsErr *net.DNSError
			if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
				return finish(false, "DNS_NOT_FOUND", "the published host does not resolve")
			}
			return finish(false, "DNS_FAILED", "the published host could not be resolved")
		}
		if len(addresses) > 4 {
			addresses = addresses[:4]
		}
		return finish(true, "", "resolved: "+strings.Join(addresses, ", "))
	case KindTCPConnect:
		address := net.JoinHostPort(node.Host, fmt.Sprint(*inbound.AdvertisedPort))
		conn, err := s.dialer.DialContext(ctx, "tcp", address)
		if err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return finish(false, "CONNECT_TIMEOUT", "the TCP connection exceeded the diagnostic deadline")
			}
			if errors.Is(err, context.DeadlineExceeded) {
				return finish(false, "CONNECT_TIMEOUT", "the TCP connection exceeded the diagnostic deadline")
			}
			return finish(false, "CONNECT_FAILED", "the published TCP endpoint is not reachable")
		}
		_ = conn.Close()
		return finish(true, "", "connected to the published endpoint")
	case KindTLSHandshake:
		return s.tlsHandshake(ctx, start, node.Host, *inbound.AdvertisedPort, inbound, false)
	case KindProtocolCanary:
		host := inbound.ListenAddress
		switch host {
		case "", "0.0.0.0":
			host = "127.0.0.1"
		case "::":
			host = "::1"
		}
		return s.tlsHandshake(ctx, start, host, *inbound.ListenPort, inbound, true)
	case KindXrayAPIProbe:
		if s.stats == nil {
			return finish(false, "API_UNAVAILABLE", "the Xray API probe is not configured")
		}
		if err := s.stats.Probe(ctx); err != nil {
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return finish(false, "API_TIMEOUT", "the Xray API probe exceeded the diagnostic deadline")
			}
			return finish(false, "API_UNAVAILABLE", "the fixed loopback Xray API is not available")
		}
		return finish(true, "", "the fixed loopback Xray API is reachable")
	}
	return finish(false, "UNSUPPORTED", "the diagnostic action is not supported")
}

func (s *Service) tlsHandshake(ctx context.Context, start time.Time, host string, port uint32,
	inbound *inboundTarget, canary bool) CheckResult {
	result := CheckResult{Name: KindTLSHandshakeString(canary)}
	serverName := inbound.ServerName
	if serverName == "" {
		serverName = host
	}
	config := &tls.Config{
		ServerName: serverName,
		RootCAs:    s.rootCAs,
		MinVersion: tls.VersionTLS12,
		NextProtos: append([]string(nil), inbound.ALPN...),
	}
	dialer := &tls.Dialer{NetDialer: s.dialer, Config: config}
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(host, fmt.Sprint(port)))
	finish := func(ok bool, code, detail string) CheckResult {
		result.OK = ok
		result.Code = code
		result.Detail = detail
		result.DurationMs = time.Since(start).Milliseconds()
		return result
	}
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
			return finish(false, "TLS_TIMEOUT", "the TLS handshake exceeded the diagnostic deadline")
		}
		var certErr *tls.CertificateVerificationError
		if errors.As(err, &certErr) {
			return finish(false, "TLS_CERT_INVALID", "the peer certificate did not verify")
		}
		var alert tls.AlertError
		if errors.As(err, &alert) {
			return finish(false, "TLS_FAILED", "the peer rejected the TLS handshake")
		}
		return finish(false, "TLS_FAILED", "the TLS handshake failed")
	}
	defer conn.Close()
	state := conn.(*tls.Conn).ConnectionState()
	if len(inbound.ALPN) > 0 && state.NegotiatedProtocol == "" {
		return finish(false, "CANARY_ALPN_MISMATCH", "the peer did not negotiate a configured ALPN protocol")
	}
	detail := fmt.Sprintf("TLS %s, cipher %s", tlsVersionName(state.Version), tls.CipherSuiteName(state.CipherSuite))
	if len(state.PeerCertificates) > 0 {
		detail += fmt.Sprintf(", certificate expires %s", state.PeerCertificates[0].NotAfter.UTC().Format(time.RFC3339))
	}
	if canary {
		detail += "; credential-level authentication was not performed"
	}
	return finish(true, "", detail)
}

// KindTLSHandshakeString labels a TLS result for the canary variant.
func KindTLSHandshakeString(canary bool) string {
	if canary {
		return string(KindProtocolCanary)
	}
	return string(KindTLSHandshake)
}

func tlsVersionName(version uint16) string {
	switch version {
	case tls.VersionTLS13:
		return "1.3"
	case tls.VersionTLS12:
		return "1.2"
	case tls.VersionTLS11:
		return "1.1"
	case tls.VersionTLS10:
		return "1.0"
	default:
		return fmt.Sprintf("0x%04x", version)
	}
}

func (s *Service) insert(ctx context.Context, run *Run) error {
	const op = "diagnostic.Service.insert"
	results, err := json.Marshal(run.Results)
	if err != nil {
		return core.NewErrorf(core.ErrInternal, op, "encode results: %v", err)
	}
	var inbound any
	if strings.TrimSpace(run.InboundID) != "" {
		inbound = run.InboundID
	}
	var actor any
	if strings.TrimSpace(run.ActorAdminID) != "" {
		actor = run.ActorAdminID
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO diagnostic_runs
			(id, actor_admin_id, node_id, inbound_id, kind, state, started_at_ms,
			 finished_at_ms, results_json, error_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		run.ID, actor, run.NodeID, inbound, string(run.Kind), string(run.State),
		run.StartedAtMs, run.FinishedAtMs, string(results), nullable(run.ErrorCode)); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "store diagnostic run: %v", err)
	}
	return nil
}

// History returns the bounded diagnostic history of a node.
func (s *Service) History(ctx context.Context, nodeID string, limit int) ([]Run, error) {
	const op = "diagnostic.Service.History"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `
		SELECT id, COALESCE(actor_admin_id,''), node_id, COALESCE(inbound_id,''), kind, state,
		       started_at_ms, finished_at_ms, results_json, COALESCE(error_code,'')
		FROM diagnostic_runs`
	args := []any{}
	if strings.TrimSpace(nodeID) != "" {
		query += ` WHERE node_id = ?`
		args = append(args, nodeID)
	}
	query += ` ORDER BY started_at_ms DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read diagnostic runs: %v", err)
	}
	defer rows.Close()
	out := []Run{}
	for rows.Next() {
		var run Run
		var kind, state string
		var results []byte
		if err := rows.Scan(&run.ID, &run.ActorAdminID, &run.NodeID, &run.InboundID,
			&kind, &state, &run.StartedAtMs, &run.FinishedAtMs, &results, &run.ErrorCode); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan diagnostic run: %v", err)
		}
		run.Kind = Kind(kind)
		run.State = RunState(state)
		if err := json.Unmarshal(results, &run.Results); err != nil {
			run.Results = nil
		}
		out = append(out, run)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read diagnostic runs: %v", err)
	}
	return out, nil
}

func nullable(value string) any {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return value
}
