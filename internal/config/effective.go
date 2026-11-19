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
	"sort"
	"strings"

	"netdock/internal/core"
	"netdock/internal/database"
	"netdock/internal/secret"
)

var protectedTopLevel = map[string]bool{
	"api": true, "stats": true, "policy": true, "inbounds": true,
}

var ErrEffectiveConflict = errors.New("effective configuration changed")

type DesiredState struct {
	Generation int64
	Config     core.DesiredConfig
}

type DesiredProvider interface {
	Desired(ctx context.Context, nodeID string) (DesiredState, error)
}

type ProtectedRange struct {
	Path  string `json:"path"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type EffectiveDocument struct {
	Content         []byte
	EditableContent []byte
	DesiredSHA256   string
	AppliedSHA256   string
	Protected       []ProtectedRange
}

type PreparedDocument struct {
	Effective  []byte
	Editable   []byte
	Secrets    []string
	SHA256     string
	Generation int64
}

type ApplyInput struct {
	NodeID                string
	Editable              []byte
	ExpectedDesiredSHA256 string
	ExpectedAppliedSHA256 string
	AdminID               string
}

type EffectiveServiceConfig struct {
	DB       *sql.DB
	Keyring  *secret.Keyring
	Renderer Renderer
	Desired  DesiredProvider
}

type EffectiveService struct {
	db       *sql.DB
	keyring  *secret.Keyring
	renderer Renderer
	desired  DesiredProvider
}

func NewEffectiveService(cfg EffectiveServiceConfig) (*EffectiveService, error) {
	switch {
	case cfg.DB == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewEffectiveService", "database is required")
	case cfg.Keyring == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewEffectiveService", "keyring is required")
	case cfg.Renderer == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewEffectiveService", "renderer is required")
	case cfg.Desired == nil:
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewEffectiveService", "desired provider is required")
	}
	return &EffectiveService{db: cfg.DB, keyring: cfg.Keyring, renderer: cfg.Renderer, desired: cfg.Desired}, nil
}

func (s *EffectiveService) Prepare(ctx context.Context, input ApplyInput) (*PreparedDocument, error) {
	prepared, err := s.Preview(ctx, input)
	if err != nil {
		return nil, err
	}
	if err := s.Accept(ctx, input, prepared); err != nil {
		return nil, err
	}
	return prepared, nil
}

// Preview composes a candidate without changing persistent desired state.
func (s *EffectiveService) Preview(ctx context.Context, input ApplyInput) (*PreparedDocument, error) {
	if strings.TrimSpace(input.NodeID) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "config.EffectiveService.Preview", "node id is required")
	}
	editable, err := decodeEditable(input.Editable)
	if err != nil {
		return nil, err
	}
	state, err := s.desired.Desired(ctx, input.NodeID)
	if err != nil {
		return nil, err
	}
	content, _, err := s.compose(state.Config, editable)
	if err != nil {
		return nil, err
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, content); err != nil {
		return nil, core.NewErrorf(core.ErrInternal, "config.EffectiveService.Preview", "compact effective configuration: %v", err)
	}
	content = compact.Bytes()
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	return &PreparedDocument{Effective: content, Editable: append([]byte(nil), input.Editable...), Secrets: snapshotSecrets(state.Config), SHA256: digest, Generation: state.Generation + 1}, nil
}

// Accept persists a candidate only after external validation succeeded.
func (s *EffectiveService) Accept(ctx context.Context, input ApplyInput, prepared *PreparedDocument) error {
	if prepared == nil || prepared.SHA256 == "" {
		return core.NewError(core.ErrInvalidArgument, "config.EffectiveService.Accept", "prepared configuration is required")
	}
	active, err := s.keyring.Active()
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "config.EffectiveService.Accept", "load active key: %v", err)
	}
	ciphertext, nonce, err := active.Seal(input.Editable, effectiveAAD(input.NodeID))
	if err != nil {
		return core.NewErrorf(core.ErrInternal, "config.EffectiveService.Accept", "encrypt editable configuration: %v", err)
	}
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		var desiredSHA, appliedSHA string
		err := tx.QueryRowContext(ctx, `SELECT desired_sha256, applied_sha256 FROM effective_configs WHERE node_id=?`, input.NodeID).Scan(&desiredSHA, &appliedSHA)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if input.ExpectedDesiredSHA256 != "" && input.ExpectedDesiredSHA256 != desiredSHA {
			return core.NewError(ErrEffectiveConflict, "config.EffectiveService.Prepare", "the desired configuration changed")
		}
		if input.ExpectedAppliedSHA256 != "" && input.ExpectedAppliedSHA256 != appliedSHA {
			return core.NewError(ErrEffectiveConflict, "config.EffectiveService.Prepare", "the applied configuration changed")
		}
		var admin any
		if strings.TrimSpace(input.AdminID) != "" {
			admin = input.AdminID
		}
		_, err = tx.ExecContext(ctx, `
			INSERT INTO effective_configs(node_id,editable_content,editable_ciphertext,editable_nonce,key_version,desired_sha256,applied_sha256,updated_by_admin_id,created_at_ms,updated_at_ms)
			VALUES(?,NULL,?,?,?,?, '',?,unixepoch('subsec')*1000,unixepoch('subsec')*1000)
			ON CONFLICT(node_id) DO UPDATE SET editable_content=NULL,editable_ciphertext=excluded.editable_ciphertext,
			editable_nonce=excluded.editable_nonce,key_version=excluded.key_version,desired_sha256=excluded.desired_sha256,
			updated_by_admin_id=excluded.updated_by_admin_id,updated_at_ms=unixepoch('subsec')*1000`,
			input.NodeID, ciphertext, nonce, active.KeyVersion(), prepared.SHA256, admin)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE nodes SET desired_generation=?, updated_at_ms=unixepoch('subsec')*1000 WHERE id=?`, prepared.Generation, input.NodeID)
		return err
	})
	return err
}

// MarkApplied advances the applied digest after authoritative verification.
func (s *EffectiveService) MarkApplied(ctx context.Context, nodeID, digest string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE effective_configs SET applied_sha256=?, updated_at_ms=unixepoch('subsec')*1000 WHERE node_id=? AND desired_sha256=?`, digest, nodeID, digest)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, "config.EffectiveService.MarkApplied", "update applied digest: %v", err)
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return core.NewError(ErrEffectiveConflict, "config.EffectiveService.MarkApplied", "the desired configuration changed before verification")
	}
	return nil
}

func (s *EffectiveService) Get(ctx context.Context, nodeID string) (*EffectiveDocument, error) {
	var plaintext, ciphertext, nonce []byte
	var keyVersion sql.NullInt64
	var desiredSHA, appliedSHA string
	err := s.db.QueryRowContext(ctx, `SELECT editable_content,editable_ciphertext,editable_nonce,key_version,desired_sha256,applied_sha256 FROM effective_configs WHERE node_id=?`, nodeID).
		Scan(&plaintext, &ciphertext, &nonce, &keyVersion, &desiredSHA, &appliedSHA)
	if errors.Is(err, sql.ErrNoRows) {
		plaintext = []byte(`{}`)
	} else if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.EffectiveService.Get", "read effective configuration: %v", err)
	} else if len(ciphertext) > 0 {
		if !keyVersion.Valid {
			return nil, core.NewError(core.ErrInternal, "config.EffectiveService.Get", "encrypted configuration has no key version")
		}
		cipher, err := s.keyring.For(int(keyVersion.Int64))
		if err != nil {
			return nil, err
		}
		plaintext, err = cipher.Open(ciphertext, nonce, effectiveAAD(nodeID))
		if err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, "config.EffectiveService.Get", "decrypt editable configuration: %v", err)
		}
	}
	editable, err := decodeEditable(plaintext)
	if err != nil {
		return nil, err
	}
	state, err := s.desired.Desired(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	content, protected, err := s.compose(state.Config, editable)
	if err != nil {
		return nil, err
	}
	return &EffectiveDocument{Content: content, EditableContent: plaintext, DesiredSHA256: desiredSHA, AppliedSHA256: appliedSHA, Protected: protected}, nil
}

func decodeEditable(content []byte) (map[string]json.RawMessage, error) {
	if len(content) == 0 {
		content = []byte(`{}`)
	}
	if err := validateJSONDocument(content); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, "config.decodeEditable", "%v", err)
	}
	var editable map[string]json.RawMessage
	if err := json.Unmarshal(content, &editable); err != nil {
		return nil, err
	}
	for key := range editable {
		if protectedTopLevel[key] {
			return nil, core.NewErrorf(core.ErrInvalidArgument, "config.decodeEditable", "the managed /%s section is read-only", key)
		}
	}
	return editable, nil
}

func (s *EffectiveService) compose(desired core.DesiredConfig, editable map[string]json.RawMessage) ([]byte, []ProtectedRange, error) {
	rendered, err := s.renderer.Render(desired)
	if err != nil {
		return nil, nil, err
	}
	var complete map[string]json.RawMessage
	if err := json.Unmarshal(rendered.Content, &complete); err != nil {
		return nil, nil, fmt.Errorf("decode rendered configuration: %w", err)
	}
	for key, value := range editable {
		complete[key] = value
	}
	content, err := json.MarshalIndent(complete, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	keys := make([]string, 0, len(protectedTopLevel))
	for key := range protectedTopLevel {
		if _, ok := complete[key]; ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	protected := make([]ProtectedRange, 0, len(keys))
	for _, key := range keys {
		protected = append(protected, ProtectedRange{Path: "/" + key})
	}
	return content, protected, nil
}

func effectiveAAD(nodeID string) []byte { return []byte("netdock/effective-config/v1\x00" + nodeID) }
