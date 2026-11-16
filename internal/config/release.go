package config

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/oklog/ulid/v2"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// This file extends the revision store with the release deployment
// primitives of Task 10: a validated release revision is recorded without
// being published, then activated by atomically replacing the active file
// Xray loads, and a rollback restores a verified previous revision.
//
// The active file lives at <store>/active/<node>.json, outside the
// per-node revision directory so Inspect's strict revision scan is not
// affected.

// activeDirName is the directory of the active configuration files.
const activeDirName = "active"

// ActivePath is the fixed path of the active release configuration of a
// node. It remains an immutable audit/rollback artifact.
func (s *Store) ActivePath(nodeID string) string {
	return filepath.Join(s.dir, activeDirName, nodeID+".json")
}

// runtimeDirName holds the configuration Xray actually loads.
const runtimeDirName = "runtime"

// RuntimePath is the stable per-node file Xray loads. Phase 1 is single-node;
// CurrentRuntimePath is the node-independent path the Xray unit references.
func (s *Store) RuntimePath(nodeID string) string {
	return filepath.Join(s.dir, runtimeDirName, nodeID+".json")
}

// CurrentRuntimePath is the stable path configured as Xray's -c argument.
func (s *Store) CurrentRuntimePath() string {
	return filepath.Join(s.dir, runtimeDirName, "current.json")
}

// WriteRuntimeContent atomically replaces the stable runtime files without
// creating a revision or rollback point.
func (s *Store) WriteRuntimeContent(nodeID string, content []byte) error {
	if strings.TrimSpace(nodeID) == "" {
		return core.NewError(core.ErrInvalidArgument, "config.Store.WriteRuntimeContent", "node id is required")
	}
	if err := os.MkdirAll(filepath.Dir(s.RuntimePath(nodeID)), 0o700); err != nil {
		return err
	}
	for _, target := range []string{s.RuntimePath(nodeID), s.CurrentRuntimePath()} {
		temp, err := os.CreateTemp(filepath.Dir(target), ".effective-*.json")
		if err != nil {
			return err
		}
		name := temp.Name()
		if err := temp.Chmod(0o600); err != nil {
			temp.Close()
			_ = os.Remove(name)
			return err
		}
		if _, err := temp.Write(content); err != nil {
			temp.Close()
			_ = os.Remove(name)
			return err
		}
		if err := temp.Sync(); err != nil {
			temp.Close()
			_ = os.Remove(name)
			return err
		}
		if err := temp.Close(); err != nil {
			_ = os.Remove(name)
			return err
		}
		if err := os.Rename(name, target); err != nil {
			_ = os.Remove(name)
			return err
		}
	}
	return nil
}

// RuntimeHash returns the digest of the stable runtime file Xray loads.
func (s *Store) RuntimeHash(nodeID string) (string, bool, error) {
	content, err := os.ReadFile(s.CurrentRuntimePath())
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, core.NewErrorf(core.ErrUnavailable, "config.Store.RuntimeHash", "read the runtime file: %v", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), true, nil
}

// writeRuntimeFile atomically mirrors the published content into the runtime
// file Xray loads (per-node and the stable current alias). Recovery
// checkpoints and release deployments both use it, so a restart always loads
// the latest checkpointed desired state, including revoked users removed.
func (s *Store) writeRuntimeFile(nodeID, sourcePath string) error {
	const op = "config.Store.writeRuntimeFile"
	if s.testHookRuntimeWrite != nil {
		if err := s.testHookRuntimeWrite(); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "runtime publication failed: %v", err)
		}
	}
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read the published revision: %v", err)
	}
	runtimeDir := filepath.Join(s.dir, runtimeDirName)
	if err := os.MkdirAll(runtimeDir, nodeDirMode); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "create the runtime directory: %v", err)
	}
	for _, target := range []string{s.RuntimePath(nodeID), s.CurrentRuntimePath()} {
		tempPath := filepath.Join(runtimeDir, tmpPrefix+ulid.Make().String())
		file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, revisionFileMode)
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "create the runtime candidate: %v", err)
		}
		if _, err := file.Write(content); err != nil {
			_ = file.Close()
			_ = os.Remove(tempPath)
			return core.NewErrorf(core.ErrUnavailable, op, "write the runtime candidate: %v", err)
		}
		if err := file.Sync(); err != nil {
			_ = file.Close()
			_ = os.Remove(tempPath)
			return core.NewErrorf(core.ErrUnavailable, op, "fsync the runtime candidate: %v", err)
		}
		if err := file.Close(); err != nil {
			_ = os.Remove(tempPath)
			return core.NewErrorf(core.ErrUnavailable, op, "close the runtime candidate: %v", err)
		}
		if err := os.Rename(tempPath, target); err != nil {
			_ = os.Remove(tempPath)
			return core.NewErrorf(core.ErrUnavailable, op, "publish the runtime file: %v", err)
		}
	}
	return fsyncDir(runtimeDir)
}

// ActiveHash returns the digest of the active file. exists is false when
// the file does not exist yet.
func (s *Store) ActiveHash(nodeID string) (digest string, exists bool, err error) {
	path := s.ActivePath(nodeID)
	content, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return "", false, nil
	}
	if err != nil {
		return "", false, core.NewErrorf(core.ErrUnavailable, "config.Store.ActiveHash", "read the active file: %v", err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), true, nil
}

// InsertPreparedRevision records a prepared candidate without publishing
// it. The candidate file stays a temporary file until ActivatePreparedRevision.
func (s *Store) InsertPreparedRevision(ctx context.Context, lease *coordination.Lease, prepared *PreparedRevision, state State) (*Revision, error) {
	const op = "config.Store.InsertPreparedRevision"
	if lease == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	if prepared == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "prepared revision is required")
	}
	if lease.NodeID != prepared.NodeID {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "lease is for node %q, candidate for %q", lease.NodeID, prepared.NodeID)
	}
	id := ulid.Make().String()
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, prepared.Generation); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO config_revisions
				(id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms)
			VALUES (?, ?, ?, ?, ?, ?, ?, `+dbNow+`)`,
			id, prepared.NodeID, prepared.Generation, string(prepared.Kind), string(state),
			prepared.FinalPath, prepared.SHA256); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "insert revision: %v", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.FindRevision(ctx, id)
}

// FindRevision returns a revision by id.
func (s *Store) FindRevision(ctx context.Context, id string) (*Revision, error) {
	const op = "config.Store.FindRevision"
	var revision Revision
	var kind, state string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions WHERE id = ?`, id).Scan(
		&revision.ID, &revision.NodeID, &revision.Generation, &kind, &state,
		&revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, op, "revision %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read revision: %v", err)
	}
	revision.Kind = Kind(kind)
	revision.State = State(state)
	return &revision, nil
}

// SetRevisionState changes the lifecycle state of a revision under the
// lease fence.
func (s *Store) SetRevisionState(ctx context.Context, lease *coordination.Lease, revisionID string, state State) error {
	const op = "config.Store.SetRevisionState"
	if lease == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	revision, err := s.FindRevision(ctx, revisionID)
	if err != nil {
		return err
	}
	if revision.NodeID != lease.NodeID {
		return core.NewErrorf(core.ErrInvalidArgument, op, "the revision belongs to another node")
	}
	return database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, revision.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = ? WHERE id = ?`, string(state), revisionID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update revision state: %v", err)
		}
		return nil
	})
}

// ActivatePreparedRevision publishes the prepared candidate as the active
// release configuration: the revision file is renamed into place, the
// active file is replaced atomically, and the revision, the previous active
// revision and the node pointer are recorded inside one fenced IMMEDIATE
// transaction.
//
// previous is the revision that was ACTIVE before this activation (nil when
// this is the first release). The caller uses it for rollback.
func (s *Store) ActivatePreparedRevision(ctx context.Context, lease *coordination.Lease, revisionID string, prepared *PreparedRevision) (*Revision, *Revision, error) {
	const op = "config.Store.ActivatePreparedRevision"
	if lease == nil {
		return nil, nil, core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	if prepared == nil {
		return nil, nil, core.NewError(core.ErrInvalidArgument, op, "prepared revision is required")
	}
	var activated, previous *Revision
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, prepared.Generation); err != nil {
			return err
		}
		current, err := revisionTx(ctx, tx, revisionID)
		if err != nil {
			return err
		}
		if current.NodeID != prepared.NodeID || current.ContentSHA256 != prepared.SHA256 {
			return core.NewError(core.ErrInvalidArgument, op, "the revision does not match the prepared candidate")
		}
		previous, err = findActiveReleaseTx(ctx, tx, prepared.NodeID, revisionID)
		if err != nil {
			return err
		}
		if err := publishFile(prepared); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "%v", err)
		}
		if err := fsyncDir(filepath.Dir(prepared.FinalPath)); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "fsync the revision directory: %v", err)
		}
		if err := s.writeActiveFile(prepared.NodeID, prepared.FinalPath); err != nil {
			return err
		}
		if err := s.writeRuntimeFile(prepared.NodeID, prepared.FinalPath); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'SUPERSEDED'
			WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE' AND id <> ?`,
			prepared.NodeID, revisionID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "supersede the previous revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'ACTIVE' WHERE id = ?`, revisionID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "activate the revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET active_revision_id = ?, updated_at_ms = `+dbNow+` WHERE id = ?`,
			revisionID, prepared.NodeID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update the node active revision: %v", err)
		}
		if s.testHookBeforeCommit != nil {
			if err := s.testHookBeforeCommit(); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	activated, err = s.FindRevision(ctx, revisionID)
	if err != nil {
		return nil, nil, err
	}
	if prepared.TempPath != prepared.FinalPath {
		_ = os.Remove(prepared.TempPath)
	}
	return activated, previous, nil
}

// RestoreActive restores a verified historical revision as the active
// configuration. The revision file is verified against its recorded digest
// first: a file with unknown content is never written.
func (s *Store) RestoreActive(ctx context.Context, lease *coordination.Lease, revision *Revision) error {
	const op = "config.Store.RestoreActive"
	if lease == nil || revision == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease and revision are required")
	}
	if revision.NodeID != lease.NodeID {
		return core.NewErrorf(core.ErrInvalidArgument, op, "the revision belongs to another node")
	}
	return database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, revision.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		digest, err := digestFile(revision.ContentPath)
		if err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "read the rollback revision: %v", err)
		}
		if digest != revision.ContentSHA256 {
			return core.NewError(core.ErrUnavailable, op, "the rollback revision does not match its recorded digest")
		}
		if err := s.writeActiveFile(revision.NodeID, revision.ContentPath); err != nil {
			return err
		}
		if err := s.writeRuntimeFile(revision.NodeID, revision.ContentPath); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'SUPERSEDED'
			WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE' AND id <> ?`,
			revision.NodeID, revision.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "supersede the failed revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'ACTIVE' WHERE id = ?`, revision.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "reactivate the previous revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET active_revision_id = ?, updated_at_ms = `+dbNow+` WHERE id = ?`,
			revision.ID, revision.NodeID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update the node active revision: %v", err)
		}
		return nil
	})
}

// writeActiveFile atomically replaces the active file with the content of
// sourcePath: temp file, fsync, rename, fsync directory.
func (s *Store) writeActiveFile(nodeID, sourcePath string) error {
	const op = "config.Store.writeActiveFile"
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "read the published revision: %v", err)
	}
	activeDir := filepath.Join(s.dir, activeDirName)
	if err := os.MkdirAll(activeDir, nodeDirMode); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "create the active directory: %v", err)
	}
	tempPath := filepath.Join(activeDir, tmpPrefix+ulid.Make().String())
	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, revisionFileMode)
	if err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "create the active candidate: %v", err)
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return core.NewErrorf(core.ErrUnavailable, op, "write the active candidate: %v", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return core.NewErrorf(core.ErrUnavailable, op, "fsync the active candidate: %v", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return core.NewErrorf(core.ErrUnavailable, op, "close the active candidate: %v", err)
	}
	if err := os.Rename(tempPath, s.ActivePath(nodeID)); err != nil {
		_ = os.Remove(tempPath)
		return core.NewErrorf(core.ErrUnavailable, op, "publish the active file: %v", err)
	}
	if err := fsyncDir(activeDir); err != nil {
		return core.NewErrorf(core.ErrUnavailable, op, "fsync the active directory: %v", err)
	}
	return nil
}

// revisionTx reads a revision inside the caller's transaction.
func revisionTx(ctx context.Context, tx *sql.Tx, id string) (*Revision, error) {
	var revision Revision
	var kind, state string
	err := tx.QueryRowContext(ctx, `
		SELECT id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions WHERE id = ?`, id).Scan(
		&revision.ID, &revision.NodeID, &revision.Generation, &kind, &state,
		&revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, core.NewErrorf(core.ErrNotFound, "config.revisionTx", "revision %q does not exist", id)
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.revisionTx", "read revision: %v", err)
	}
	revision.Kind = Kind(kind)
	revision.State = State(state)
	return &revision, nil
}

// findActiveReleaseTx returns the ACTIVE RELEASE revision other than
// excludeID, if any.
func findActiveReleaseTx(ctx context.Context, tx *sql.Tx, nodeID, excludeID string) (*Revision, error) {
	var id string
	err := tx.QueryRowContext(ctx, `
		SELECT id FROM config_revisions
		WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE' AND id <> ?
		ORDER BY created_at_ms DESC LIMIT 1`, nodeID, excludeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.findActiveRelease", "read the previous revision: %v", err)
	}
	return revisionTx(ctx, tx, id)
}

// generationTx returns the desired generation of a node inside a
// transaction. It mirrors the unexported helper of store.go.
func generationTx(ctx context.Context, tx *sql.Tx, nodeID string) (int64, error) {
	var generation int64
	err := tx.QueryRowContext(ctx, `SELECT desired_generation FROM nodes WHERE id = ?`, nodeID).Scan(&generation)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewErrorf(core.ErrNotFound, "config.generation", "node %q does not exist", nodeID)
	}
	if err != nil {
		return 0, core.NewErrorf(core.ErrUnavailable, "config.generation", "read the desired generation: %v", err)
	}
	return generation, nil
}

// dbNow is the database clock expression used for all timestamps.
const dbNow = `CAST(unixepoch('subsec')*1000 AS INTEGER)`

// MarkReleaseActive records a published release revision as ACTIVE without
// touching the active file. Recovery uses it when the active file already
// matches the candidate but the activation transaction did not commit.
func (s *Store) MarkReleaseActive(ctx context.Context, lease *coordination.Lease, revision *Revision) error {
	const op = "config.Store.MarkReleaseActive"
	if lease == nil || revision == nil {
		return core.NewError(core.ErrInvalidArgument, op, "lease and revision are required")
	}
	return database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, revision.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'SUPERSEDED'
			WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE' AND id <> ?`,
			revision.NodeID, revision.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "supersede the active revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'ACTIVE' WHERE id = ?`, revision.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "activate the revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET active_revision_id = ?, updated_at_ms = `+dbNow+` WHERE id = ?`,
			revision.ID, revision.NodeID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update the node active revision: %v", err)
		}
		return nil
	})
}

// ActiveRelease returns the currently ACTIVE RELEASE revision of a node, or
// nil when the node has no active release. It filters by state: the newest
// revision by generation may be SUPERSEDED after a rollback.
func (s *Store) ActiveRelease(ctx context.Context, nodeID string) (*Revision, error) {
	const op = "config.Store.ActiveRelease"
	var revision Revision
	var kind, state string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions
		WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE'
		ORDER BY created_at_ms DESC LIMIT 1`, nodeID).Scan(
		&revision.ID, &revision.NodeID, &revision.Generation, &kind, &state,
		&revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read the active release: %v", err)
	}
	revision.Kind = Kind(kind)
	revision.State = State(state)
	return &revision, nil
}

// ActivateExistingRevision publishes an already recorded RELEASE revision as
// the active configuration. It is the rollback primitive: the selected file
// is verified against its digest, the active and runtime files are replaced
// atomically, the previous active release is superseded and the node pointer
// is updated inside one fenced IMMEDIATE transaction.
//
// It never creates or modifies revision content; rollback MUST NOT synthesize
// a new revision row because the (node, generation, kind) contract belongs to
// the renderer.
func (s *Store) ActivateExistingRevision(ctx context.Context, lease *coordination.Lease, revision *Revision) (*Revision, *Revision, error) {
	const op = "config.Store.ActivateExistingRevision"
	if lease == nil || revision == nil {
		return nil, nil, core.NewError(core.ErrInvalidArgument, op, "lease and revision are required")
	}
	if revision.NodeID != lease.NodeID {
		return nil, nil, core.NewErrorf(core.ErrInvalidArgument, op, "the revision belongs to another node")
	}
	if revision.Kind != KindRelease {
		return nil, nil, core.NewErrorf(core.ErrInvalidArgument, op, "only a RELEASE revision can be activated")
	}
	if revision.State == StateRejected {
		return nil, nil, core.NewErrorf(core.ErrInvalidArgument, op, "a rejected revision cannot be activated")
	}
	digest, err := digestFile(revision.ContentPath)
	if err != nil {
		return nil, nil, core.NewErrorf(core.ErrUnavailable, op, "read the rollback revision: %v", err)
	}
	if digest != revision.ContentSHA256 {
		return nil, nil, core.NewError(core.ErrUnavailable, op,
			"the rollback revision does not match its recorded digest")
	}

	var activated, previous *Revision
	err = database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		generation, err := generationTx(ctx, tx, revision.NodeID)
		if err != nil {
			return err
		}
		if err := lease.AssertCurrent(tx, generation); err != nil {
			return err
		}
		current, err := revisionTx(ctx, tx, revision.ID)
		if err != nil {
			return err
		}
		if current.NodeID != lease.NodeID || current.Kind != KindRelease {
			return core.NewErrorf(core.ErrInvalidArgument, op, "the revision changed identity")
		}
		if current.State == StateRejected {
			return core.NewErrorf(core.ErrInvalidArgument, op, "a rejected revision cannot be activated")
		}
		previous, err = findActiveReleaseTx(ctx, tx, current.NodeID, current.ID)
		if err != nil {
			return err
		}
		if err := s.writeActiveFile(current.NodeID, current.ContentPath); err != nil {
			return err
		}
		if err := s.writeRuntimeFile(current.NodeID, current.ContentPath); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'SUPERSEDED'
			WHERE node_id = ? AND kind = 'RELEASE' AND state = 'ACTIVE' AND id <> ?`,
			current.NodeID, current.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "supersede the previous revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE config_revisions SET state = 'ACTIVE' WHERE id = ?`, current.ID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "activate the revision: %v", err)
		}
		if _, err := tx.ExecContext(ctx, `
			UPDATE nodes SET active_revision_id = ?, updated_at_ms = `+dbNow+` WHERE id = ?`,
			current.ID, current.NodeID); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "update the node active revision: %v", err)
		}
		if s.testHookBeforeCommit != nil {
			if err := s.testHookBeforeCommit(); err != nil {
				return err
			}
		}
		current.State = StateActive
		activated = current
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	return activated, previous, nil
}

// FindReleaseRevision returns the RELEASE revision of a node and
// generation, or nil. Publication is idempotent per generation: the
// renderer is deterministic, so a replayed publish must reuse the revision
// instead of inserting a conflicting one.
func (s *Store) FindReleaseRevision(ctx context.Context, nodeID string, generation int64) (*Revision, error) {
	const op = "config.Store.FindReleaseRevision"
	var id string
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM config_revisions
		WHERE node_id = ? AND generation = ? AND kind = 'RELEASE'`, nodeID, generation).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read the release revision: %v", err)
	}
	return s.FindRevision(ctx, id)
}

// ListRevisions returns the newest revisions of a node, optionally filtered
// by kind. Paths are returned for internal callers; the API must not expose
// them.
func (s *Store) ListRevisions(ctx context.Context, nodeID string, kind Kind, limit int) ([]Revision, error) {
	const op = "config.Store.ListRevisions"
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	query := `
		SELECT id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions WHERE node_id = ?`
	args := []any{nodeID}
	if kind != "" {
		query += ` AND kind = ?`
		args = append(args, string(kind))
	}
	query += ` ORDER BY created_at_ms DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read revisions: %v", err)
	}
	defer rows.Close()
	var revisions []Revision
	for rows.Next() {
		var revision Revision
		var kindValue, state string
		if err := rows.Scan(&revision.ID, &revision.NodeID, &revision.Generation, &kindValue,
			&state, &revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs); err != nil {
			return nil, core.NewErrorf(core.ErrUnavailable, op, "scan revision: %v", err)
		}
		revision.Kind = Kind(kindValue)
		revision.State = State(state)
		revisions = append(revisions, revision)
	}
	if err := rows.Err(); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "read revisions: %v", err)
	}
	return revisions, nil
}
