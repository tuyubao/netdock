package config

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"unicode/utf8"

	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

// MaxDraftBytes bounds a raw Xray JSON draft. The limit is deliberately well
// below the HTTP body limit so a draft can never exhaust memory or the
// SQLite row.
const MaxDraftBytes = 256 << 10

// maxJSONDepth bounds nesting to reject hostile documents before decoding.
const maxJSONDepth = 64

// Draft is the mutable raw Xray JSON document of one node.
type Draft struct {
	// NodeID is the owning node.
	NodeID string
	// Content is the exact submitted bytes.
	Content []byte
	// SHA256 is the hex digest of Content.
	SHA256 string
	// UpdatedByAdminID is the last editor, when known.
	UpdatedByAdminID string
	// UpdatedAtMs comes from the database clock.
	UpdatedAtMs int64
}

// TLSPathValidator proves that a certificate/key pair is a readable,
// matching pair inside the server-controlled TLS directory. It is
// implemented by inbound.TLSResolver.
type TLSPathValidator interface {
	ValidatePair(certificatePath, keyPath string) error
}

// DraftServiceConfig configures a DraftService.
type DraftServiceConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Validator runs the pinned Xray validation. Nil means the validate
	// endpoint truthfully reports the validator as unavailable.
	Validator Validator
	// TLS validates the certificate/key references of a draft. It is
	// required.
	TLS TLSPathValidator
	// Keyring encrypts drafts and keeps old drafts readable across key rotation.
	Keyring *secret.Keyring
}

// DraftService owns raw Xray JSON drafts. Saving enforces the size limit and
// a strict JSON document; validation additionally runs the NetDock semantic
// checks and the pinned Xray binary.
type DraftService struct {
	db        *sql.DB
	validator Validator
	tls       TLSPathValidator
	keyring   *secret.Keyring
}

// NewDraftService returns a DraftService.
func NewDraftService(cfg DraftServiceConfig) (*DraftService, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewDraftService", "database is required")
	}
	if cfg.TLS == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewDraftService", "TLS validator is required")
	}
	if cfg.Keyring == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewDraftService", "keyring is required")
	}
	service := &DraftService{db: cfg.DB, validator: cfg.Validator, tls: cfg.TLS, keyring: cfg.Keyring}
	if err := service.migratePlaintext(context.Background()); err != nil {
		return nil, err
	}
	return service, nil
}

// Save stores the exact draft bytes after checking the size and the strict
// JSON document rules. Semantic and pinned Xray validation happen in
// Validate; a saved draft is not a deployable revision.
func (s *DraftService) Save(ctx context.Context, nodeID string, content []byte, adminID string) (*Draft, error) {
	const op = "config.DraftService.Save"
	if err := validateNodeID(nodeID); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	if err := s.assertNode(ctx, nodeID); err != nil {
		return nil, err
	}
	if len(content) == 0 {
		return nil, core.NewError(core.ErrInvalidArgument, op, "draft content is required")
	}
	if len(content) > MaxDraftBytes {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op,
			"the draft exceeds the %d byte limit", MaxDraftBytes)
	}
	if err := validateJSONDocument(content); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	active, err := s.keyring.Active()
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "load the active draft key: %v", err)
	}
	ciphertext, nonce, err := active.Seal(content, draftAAD(nodeID))
	if err != nil {
		return nil, core.NewErrorf(core.ErrInternal, op, "encrypt the draft: %v", err)
	}
	var updatedBy any
	if strings.TrimSpace(adminID) != "" {
		updatedBy = adminID
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO config_drafts
				(node_id, content, content_ciphertext, content_nonce, key_version, content_sha256, updated_by_admin_id, created_at_ms, updated_at_ms)
			VALUES (?, NULL, ?, ?, ?, ?, ?, `+dbNow+`, `+dbNow+`)
			ON CONFLICT(node_id) DO UPDATE SET
				content = NULL,
				content_ciphertext = excluded.content_ciphertext,
				content_nonce = excluded.content_nonce,
				key_version = excluded.key_version,
				content_sha256 = excluded.content_sha256,
				updated_by_admin_id = excluded.updated_by_admin_id,
				updated_at_ms = `+dbNow,
			nodeID, ciphertext, nonce, active.KeyVersion(), digest, updatedBy)
		return err
	})
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "store the draft: %v", err)
	}
	draft, found, err := s.Get(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, core.NewError(core.ErrInternal, op, "the draft disappeared after saving")
	}
	return draft, nil
}

// Get returns the current draft of a node.
func (s *DraftService) Get(ctx context.Context, nodeID string) (*Draft, bool, error) {
	const op = "config.DraftService.Get"
	if err := validateNodeID(nodeID); err != nil {
		return nil, false, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	var (
		draft             Draft
		plaintext         sql.NullString
		ciphertext, nonce []byte
		keyVersion        sql.NullInt64
		admin             sql.NullString
	)
	err := s.db.QueryRowContext(ctx, `
		SELECT node_id, content, content_ciphertext, content_nonce, key_version,
		       content_sha256, updated_by_admin_id, updated_at_ms
		FROM config_drafts WHERE node_id = ?`, nodeID).Scan(
		&draft.NodeID, &plaintext, &ciphertext, &nonce, &keyVersion,
		&draft.SHA256, &admin, &draft.UpdatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, core.NewErrorf(core.ErrUnavailable, op, "read the draft: %v", err)
	}
	if plaintext.Valid {
		return nil, false, core.NewError(core.ErrInternal, op, "plaintext draft remained after startup migration")
	}
	if !keyVersion.Valid {
		return nil, false, core.NewError(core.ErrUnavailable, op, "the draft encryption key version is unavailable")
	}
	cipher, err := s.keyring.For(int(keyVersion.Int64))
	if err != nil {
		return nil, false, core.NewErrorf(core.ErrUnavailable, op, "load the draft key: %v", err)
	}
	draft.Content, err = cipher.Open(ciphertext, nonce, draftAAD(nodeID))
	if err != nil {
		return nil, false, core.NewErrorf(core.ErrUnavailable, op, "decrypt the draft: %v", err)
	}
	if admin.Valid {
		draft.UpdatedByAdminID = admin.String
	}
	return &draft, true, nil
}

func draftAAD(nodeID string) []byte { return []byte("netdock/config-draft/" + nodeID) }

// migratePlaintext seals rows created before encrypted draft storage was
// introduced. It runs before the API becomes reachable and is idempotent.
func (s *DraftService) migratePlaintext(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT node_id, content FROM config_drafts WHERE content IS NOT NULL`)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "config.DraftService.migratePlaintext", "list plaintext drafts: %v", err)
	}
	type row struct{ nodeID, content string }
	var pending []row
	for rows.Next() {
		var item row
		if err := rows.Scan(&item.nodeID, &item.content); err != nil {
			rows.Close()
			return err
		}
		pending = append(pending, item)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range pending {
		active, err := s.keyring.Active()
		if err != nil {
			return err
		}
		ciphertext, nonce, err := active.Seal([]byte(item.content), draftAAD(item.nodeID))
		if err != nil {
			return err
		}
		result, err := s.db.ExecContext(ctx, `UPDATE config_drafts SET content=NULL, content_ciphertext=?, content_nonce=?, key_version=? WHERE node_id=? AND content IS NOT NULL`, ciphertext, nonce, active.KeyVersion(), item.nodeID)
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, "config.DraftService.migratePlaintext", "encrypt draft: %v", err)
		}
		if changed, _ := result.RowsAffected(); changed != 1 {
			return core.NewError(core.ErrUnavailable, "config.DraftService.migratePlaintext", "draft changed during encryption migration")
		}
	}
	return nil
}

// DraftValidationReport is the truthful result of validating a draft.
type DraftValidationReport struct {
	// Valid is true only when the semantic checks and the pinned binary both
	// accepted the draft.
	Valid bool
	// SemanticValid reports the NetDock semantic result.
	SemanticValid bool
	// PinnedChecked reports whether the pinned binary ran.
	PinnedChecked bool
	// Errors is the redacted union of the semantic and pinned failures.
	Errors []string
	// Validator identifies the pinned validator.
	Validator string
	// BinarySHA256 pins the validator binary.
	BinarySHA256 string
	// ContentSHA256 identifies the validated draft bytes.
	ContentSHA256 string
}

// Validate checks the saved draft with the NetDock semantics and the pinned
// Xray binary. A semantically invalid draft never reaches the binary. An
// unavailable validator is an error, never a fake success or failure.
func (s *DraftService) Validate(ctx context.Context, nodeID string) (*DraftValidationReport, error) {
	const op = "config.DraftService.Validate"
	draft, found, err := s.Get(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, core.NewErrorf(core.ErrNotFound, op, "node %q has no saved draft", nodeID)
	}
	semantic, secrets, err := validateDraftSemantics(draft.Content, s.tls)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}
	report := &DraftValidationReport{
		SemanticValid: semantic.Valid, Errors: append([]string(nil), semantic.Errors...),
		ContentSHA256: draft.SHA256,
	}
	if !semantic.Valid {
		return report, nil
	}
	if s.validator == nil {
		return nil, core.NewError(core.ErrUnavailable, op,
			"the pinned Xray validator is not configured")
	}
	path, cleanup, err := WriteValidationCandidate(draft.Content)
	if err != nil {
		return nil, err
	}
	defer cleanup()
	pinned, err := s.validator.Validate(ctx, path, secrets)
	if err != nil {
		// An execution failure is not a configuration verdict.
		return nil, err
	}
	report.PinnedChecked = true
	report.Validator = pinned.Validator
	report.BinarySHA256 = pinned.BinarySHA256
	if !pinned.Valid {
		report.Valid = false
		for _, message := range pinned.Errors {
			report.Errors = append(report.Errors, "xray: "+message)
		}
		return report, nil
	}
	report.Valid = true
	return report, nil
}

func (s *DraftService) assertNode(ctx context.Context, nodeID string) error {
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM nodes WHERE id = ?`, nodeID).Scan(&count); err != nil {
		return core.NewErrorf(core.ErrUnavailable, "config.DraftService.assertNode", "read node: %v", err)
	}
	if count != 1 {
		return core.NewErrorf(core.ErrNotFound, "config.DraftService.assertNode", "node %q does not exist", nodeID)
	}
	return nil
}

// validateJSONDocument enforces one well-formed JSON object with unique keys
// and bounded nesting. encoding/json silently keeps the last duplicate key,
// which would make a reviewed draft differ from what a reader believes.
func validateJSONDocument(content []byte) error {
	if !utf8.Valid(content) {
		return errors.New("the draft is not valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(content))
	decoder.UseNumber()
	if err := walkJSONValue(decoder, 0, true); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return errors.New("the draft contains trailing data")
	}
	return nil
}

func walkJSONValue(decoder *json.Decoder, depth int, topLevel bool) error {
	if depth > maxJSONDepth {
		return errors.New("the draft is nested too deeply")
	}
	token, err := decoder.Token()
	if err != nil {
		return errors.New("the draft is not valid JSON")
	}
	delim, ok := token.(json.Delim)
	if !ok {
		if topLevel {
			return errors.New("the draft must be a JSON object")
		}
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return errors.New("the draft is not valid JSON")
			}
			key, ok := keyToken.(string)
			if !ok {
				return errors.New("the draft is not valid JSON")
			}
			if seen[key] {
				return fmt.Errorf("the draft repeats the key %q", key)
			}
			seen[key] = true
			if err := walkJSONValue(decoder, depth+1, false); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim('}') {
			return errors.New("the draft is not valid JSON")
		}
		return nil
	case '[':
		for decoder.More() {
			if err := walkJSONValue(decoder, depth+1, false); err != nil {
				return err
			}
		}
		closing, err := decoder.Token()
		if err != nil || closing != json.Delim(']') {
			return errors.New("the draft is not valid JSON")
		}
		return nil
	default:
		return errors.New("the draft is not valid JSON")
	}
}

// draftDocument is the reviewed subset of a complete Xray configuration the
// NetDock semantics inspect.
type draftDocument struct {
	API      *draftAPI       `json:"api"`
	Stats    json.RawMessage `json:"stats"`
	Inbounds []draftInbound  `json:"inbounds"`
}

type draftAPI struct {
	Tag      string   `json:"tag"`
	Services []string `json:"services"`
}

type draftInbound struct {
	Tag      string `json:"tag"`
	Listen   string `json:"listen"`
	Port     uint32 `json:"port"`
	Protocol string `json:"protocol"`
	Settings struct {
		Clients []draftUser `json:"clients"`
		Users   []draftUser `json:"users"`
	} `json:"settings"`
	StreamSettings struct {
		Security    string `json:"security"`
		TLSSettings struct {
			Certificates []draftCertificate `json:"certificates"`
		} `json:"tlsSettings"`
	} `json:"streamSettings"`
}

type draftUser struct {
	Email    string `json:"email"`
	Password string `json:"password"`
	ID       string `json:"id"`
}

type draftCertificate struct {
	CertificateFile string `json:"certificateFile"`
	KeyFile         string `json:"keyFile"`
	Certificate     string `json:"certificate"`
	Key             string `json:"key"`
}

type semanticResult struct {
	Valid   bool
	Errors  []string
	Secrets []string
}

// validateDraftSemantics implements the NetDock-side checks: the fixed
// loopback management API, TCP+TLS inbounds only, controlled TLS files,
// unique tags and unique non-empty runtime keys.
func validateDraftSemantics(content []byte, tls TLSPathValidator) (semanticResult, []string, error) {
	var document draftDocument
	if err := json.Unmarshal(content, &document); err != nil {
		return semanticResult{}, nil, errors.New("the draft cannot be decoded")
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	if document.API == nil || strings.TrimSpace(document.API.Tag) == "" {
		add("the draft must declare the management api block")
	}
	if len(bytes.TrimSpace(document.Stats)) == 0 || string(bytes.TrimSpace(document.Stats)) == "null" {
		add("the draft must enable stats for traffic accounting")
	} else {
		var stats any
		if err := json.Unmarshal(document.Stats, &stats); err != nil {
			add("stats must be an object")
		} else if _, ok := stats.(map[string]any); !ok {
			add("stats must be an object")
		}
	}
	if document.API != nil {
		services := map[string]bool{}
		for _, service := range document.API.Services {
			if service != "HandlerService" && service != "StatsService" {
				add("the management api exposes an unsupported service %q", service)
			}
			if services[service] {
				add("the management api repeats a service %q", service)
			}
			services[service] = true
		}
		if !services["HandlerService"] || !services["StatsService"] {
			add("the management api must expose HandlerService and StatsService")
		}
	}

	tags := map[string]bool{}
	emails := map[string]bool{}
	var secrets []string
	apiInbounds := 0
	for _, inbound := range document.Inbounds {
		tag := strings.TrimSpace(inbound.Tag)
		if tag == "" {
			add("an inbound has no tag")
			continue
		}
		if tags[tag] {
			add("the inbound tag %q is repeated", tag)
			continue
		}
		tags[tag] = true
		if tag == "api" {
			apiInbounds++
			if document.API == nil || document.API.Tag != "api" {
				add("the api inbound does not match the api block")
			}
			if inbound.Protocol != "dokodemo-door" {
				add("the api inbound must use dokodemo-door")
			}
			if strings.TrimSpace(inbound.Listen) != "127.0.0.1" || inbound.Port != 10085 {
				add("the management api must listen on 127.0.0.1:10085")
			}
			continue
		}
		if inbound.Protocol == "dokodemo-door" {
			add("dokodemo-door inbounds other than the management api are not supported")
		}
		if inbound.Protocol != "trojan" && inbound.Protocol != "vless" {
			add("inbound %q uses an unsupported protocol", tag)
		}
		if listen := strings.TrimSpace(inbound.Listen); listen != "" && net.ParseIP(listen) == nil {
			add("inbound %q has an invalid listen address", tag)
		}
		if inbound.Port == 0 || inbound.Port > 65535 {
			add("inbound %q has an invalid port", tag)
		}
		if !strings.EqualFold(inbound.StreamSettings.Security, "tls") {
			add("inbound %q must use TLS", tag)
		}
		if len(inbound.StreamSettings.TLSSettings.Certificates) == 0 {
			add("inbound %q has no TLS certificate", tag)
		}
		for _, certificate := range inbound.StreamSettings.TLSSettings.Certificates {
			if certificate.Certificate != "" || certificate.Key != "" {
				add("inbound %q must reference TLS files, not inline material", tag)
				continue
			}
			if err := tls.ValidatePair(certificate.CertificateFile, certificate.KeyFile); err != nil {
				add("inbound %q: %v", tag, err)
			}
		}
		for _, user := range append(append([]draftUser(nil), inbound.Settings.Clients...), inbound.Settings.Users...) {
			email := strings.TrimSpace(user.Email)
			if email == "" {
				add("inbound %q has a user without an email runtime key", tag)
				continue
			}
			if emails[email] {
				add("the runtime key %q is repeated", email)
			}
			emails[email] = true
			if user.Password != "" {
				secrets = append(secrets, user.Password)
			}
			if user.ID != "" {
				secrets = append(secrets, user.ID)
			}
		}
	}
	if apiInbounds == 0 {
		add("the draft must include the fixed api inbound on 127.0.0.1:10085")
	}
	if apiInbounds > 1 {
		add("the draft must include exactly one api inbound")
	}
	return semanticResult{Valid: len(problems) == 0, Errors: problems}, secrets, nil
}

// WriteValidationCandidate stores content in a private temporary .json file
// for `xray run -test -c`. The extension is required because Xray infers the
// format from it. The caller must invoke cleanup.
func WriteValidationCandidate(content []byte) (string, func(), error) {
	file, err := os.CreateTemp("", "netdock-candidate-*.json")
	if err != nil {
		return "", func() {}, core.NewErrorf(core.ErrUnavailable,
			"config.WriteValidationCandidate", "create validation candidate: %v", err)
	}
	path := file.Name()
	cleanup := func() { _ = os.Remove(path) }
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, core.NewErrorf(core.ErrUnavailable,
			"config.WriteValidationCandidate", "restrict validation candidate: %v", err)
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, core.NewErrorf(core.ErrUnavailable,
			"config.WriteValidationCandidate", "write validation candidate: %v", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		cleanup()
		return "", func() {}, core.NewErrorf(core.ErrUnavailable,
			"config.WriteValidationCandidate", "sync validation candidate: %v", err)
	}
	if err := file.Close(); err != nil {
		cleanup()
		return "", func() {}, core.NewErrorf(core.ErrUnavailable,
			"config.WriteValidationCandidate", "close validation candidate: %v", err)
	}
	return path, cleanup, nil
}
