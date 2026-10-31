package config

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/oklog/ulid/v2"

	"netdock/internal/coordination"
	"netdock/internal/core"
	"netdock/internal/database"
)

// revisionNamePattern parses revision file names of the form
// <kind>.g<generation>.<sha256>.json. The name is the on-disk manifest: it
// lets recovery verify an orphaned file without trusting the database.
var revisionNamePattern = regexp.MustCompile(`^(draft|recovery|release)\.g([0-9]+)\.([0-9a-f]{64})\.json$`)

const (
	// nodeDirMode is the permission of a node's revision directory.
	nodeDirMode os.FileMode = 0o700
	// revisionFileMode is the permission of a revision file. Only the NetDock
	// service user may read it: it contains user credentials.
	revisionFileMode os.FileMode = 0o600
	// tmpPrefix marks a candidate file that has not been published yet.
	tmpPrefix = ".tmp-"
)

// StoreConfig configures a Store.
type StoreConfig struct {
	// DB is the migrated SQLite database.
	DB *sql.DB
	// Dir is the root directory of the revision files. One subdirectory per
	// node is created below it.
	Dir string
}

// Store persists configuration revisions: the content file on disk and the
// revision record in SQLite.
//
// File contract:
//
//   - every revision file is immutable and named
//     <kind>.g<generation>.<sha256>.json with mode 0600;
//   - a candidate is written to a .tmp-* file, fsynced, then renamed to its
//     final name inside the activation transaction and the node directory is
//     fsynced before the transaction commits;
//   - a crash before the commit leaves a file that Inspect classifies as
//     adoptable, because the file name carries the generation and digest;
//   - a file whose content does not match its name is a conflict and is
//     never trusted.
type Store struct {
	db  *sql.DB
	dir string

	// testHookBeforeCommit runs inside the activation transaction, right
	// before the commit, after the file rename. Tests use it to inject a
	// failure and prove the rollback and recovery behavior. It is nil in
	// production.
	testHookBeforeCommit func() error
	// testHookRuntimeWrite runs before the runtime mirror is written; tests
	// use it to prove a failure never reports the revision as effective.
	testHookRuntimeWrite func() error
}

// NewStore returns a revision store rooted at cfg.Dir.
func NewStore(cfg StoreConfig) (*Store, error) {
	if cfg.DB == nil {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewStore", "database is required")
	}
	if strings.TrimSpace(cfg.Dir) == "" {
		return nil, core.NewError(core.ErrInvalidArgument, "config.NewStore", "directory is required")
	}
	dir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, "config.NewStore", "resolve directory: %v", err)
	}
	if err := os.MkdirAll(dir, nodeDirMode); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.NewStore", "create directory: %v", err)
	}
	return &Store{db: cfg.DB, dir: dir}, nil
}

// Dir is the absolute root directory of the revision files.
func (s *Store) Dir() string { return s.dir }

// Prepare writes and fsyncs a candidate file. It performs no database work
// and no lease check: a candidate is not visible to recovery until Activate
// publishes it.
func (s *Store) Prepare(ctx context.Context, req PrepareRequest) (*PreparedRevision, error) {
	const op = "config.Store.Prepare"
	if err := validatePrepare(req); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}

	nodeDir := filepath.Join(s.dir, req.NodeID)
	if err := os.MkdirAll(nodeDir, nodeDirMode); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "create node directory: %v", err)
	}

	sum := sha256.Sum256(req.Content)
	digest := hex.EncodeToString(sum[:])
	finalPath := filepath.Join(nodeDir, fmt.Sprintf("%s.g%d.%s.json", req.Kind.filePrefix(), req.Generation, digest))
	// The real Xray validator infers the config format from the file
	// extension (`run -test -c <path>`), so the candidate keeps the .json
	// suffix it will have once published.
	tempPath := filepath.Join(nodeDir, tmpPrefix+ulid.Make().String()+".json")

	file, err := os.OpenFile(tempPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, revisionFileMode)
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, op, "create candidate: %v", err)
	}
	if _, err := file.Write(req.Content); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return nil, core.NewErrorf(core.ErrUnavailable, op, "write candidate: %v", err)
	}
	// fsync before the rename: a candidate that was never durable must not
	// replace the previous recovery file.
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(tempPath)
		return nil, core.NewErrorf(core.ErrUnavailable, op, "fsync candidate: %v", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(tempPath)
		return nil, core.NewErrorf(core.ErrUnavailable, op, "close candidate: %v", err)
	}

	return &PreparedRevision{
		NodeID:     req.NodeID,
		Generation: req.Generation,
		Kind:       req.Kind,
		TempPath:   tempPath,
		FinalPath:  finalPath,
		SHA256:     digest,
		Size:       int64(len(req.Content)),
	}, nil
}

// validateNodeID makes sure a node id is a single path segment, so no caller
// can address a revision directory outside the store.
func validateNodeID(nodeID string) error {
	if strings.TrimSpace(nodeID) == "" {
		return errors.New("node id is required")
	}
	if strings.ContainsAny(nodeID, `/\`) || nodeID == "." || nodeID == ".." {
		return errors.New("node id must be a single path segment")
	}
	return nil
}

func validatePrepare(req PrepareRequest) error {
	if err := validateNodeID(req.NodeID); err != nil {
		return err
	}
	if req.Generation < 0 {
		return errors.New("generation must not be negative")
	}
	if !req.Kind.valid() {
		return fmt.Errorf("kind %q is not allowed", req.Kind)
	}
	if len(req.Content) == 0 {
		return errors.New("content is required")
	}
	return nil
}

// Activate publishes a candidate as the active revision of its kind.
//
// The whole activation runs inside one IMMEDIATE transaction, so the
// lease/token/generation check, the rename, the directory fsync, and the
// revision insert are serialized against every other writer of the node. A
// successful commit means the published file and the database record agree;
// a failed commit leaves the file behind and Inspect reports it as
// adoptable.
func (s *Store) Activate(ctx context.Context, lease *coordination.Lease, prepared *PreparedRevision) (*Revision, error) {
	const op = "config.Store.Activate"
	if lease == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	if prepared == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "prepared revision is required")
	}
	if lease.NodeID != prepared.NodeID {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "lease is for node %q, candidate for %q", lease.NodeID, prepared.NodeID)
	}

	var revision *Revision
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, prepared.Generation); err != nil {
			return err
		}

		existing, err := findRevisionTx(ctx, tx, prepared.NodeID, prepared.Generation, prepared.Kind)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.ContentSHA256 != prepared.SHA256 {
				return core.NewErrorf(ErrRevisionConflict, op,
					"generation %d already has revision %s with a different digest", prepared.Generation, existing.ID)
			}
			// Idempotent replay: the revision is already published; make
			// sure the stable runtime file still mirrors it.
			revision = existing
			return s.writeRuntimeFile(prepared.NodeID, prepared.FinalPath)
		}

		if err := publishFile(prepared); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "%v", err)
		}
		if err := fsyncDir(filepath.Dir(prepared.FinalPath)); err != nil {
			return core.NewErrorf(core.ErrUnavailable, op, "fsync directory: %v", err)
		}
		// Xray loads the stable runtime file; recovery checkpoints update it
		// so a restart never revives a revoked credential.
		if err := s.writeRuntimeFile(prepared.NodeID, prepared.FinalPath); err != nil {
			return err
		}

		if s.testHookBeforeCommit != nil {
			if err := s.testHookBeforeCommit(); err != nil {
				return err
			}
		}

		revision, err = insertRevisionTx(ctx, tx, prepared.NodeID, prepared.Generation, prepared.Kind, prepared.FinalPath, prepared.SHA256)
		return err
	})
	if err != nil {
		return nil, err
	}

	// The temporary file is only redundant once a revision owns the content.
	if prepared.TempPath != prepared.FinalPath {
		_ = os.Remove(prepared.TempPath)
	}
	return revision, nil
}

// publishFile makes the candidate visible at its final name. A file that was
// published by an earlier failed activation is verified instead of being
// overwritten.
func publishFile(prepared *PreparedRevision) error {
	if _, err := os.Stat(prepared.FinalPath); err == nil {
		content, readErr := os.ReadFile(prepared.FinalPath)
		if readErr != nil {
			return fmt.Errorf("read published file: %w", readErr)
		}
		sum := sha256.Sum256(content)
		if hex.EncodeToString(sum[:]) != prepared.SHA256 {
			return fmt.Errorf("published file %q does not match its name", prepared.FinalPath)
		}
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat published file: %w", err)
	}
	// Re-verify the candidate right before publication: the validated bytes
	// are the bytes that become the recovery file, even if something touched
	// the temporary file after validation.
	digest, err := digestFile(prepared.TempPath)
	if err != nil {
		return fmt.Errorf("read candidate: %w", err)
	}
	if digest != prepared.SHA256 {
		return fmt.Errorf("candidate %q does not match its digest", prepared.TempPath)
	}
	if err := os.Rename(prepared.TempPath, prepared.FinalPath); err != nil {
		return fmt.Errorf("publish candidate: %w", err)
	}
	return nil
}

// fsyncDir makes a rename durable. Without it a committed revision record
// could point at a file that vanishes on a power loss.
func fsyncDir(dir string) error {
	handle, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer handle.Close()
	return handle.Sync()
}

// insertRevisionTx inserts the new ACTIVE revision and supersedes the
// previous ACTIVE revision of the same kind in the same transaction.
func insertRevisionTx(ctx context.Context, tx *sql.Tx, nodeID string, generation int64, kind Kind, path, digest string) (*Revision, error) {
	id := ulid.Make().String()

	if _, err := tx.ExecContext(ctx, `
		UPDATE config_revisions SET state = 'SUPERSEDED'
		WHERE node_id = ? AND kind = ? AND state = 'ACTIVE' AND id <> ?`,
		nodeID, string(kind), id); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.insertRevision", "supersede previous revision: %v", err)
	}

	if _, err := tx.ExecContext(ctx, `
		INSERT INTO config_revisions
			(id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms)
		VALUES (?, ?, ?, ?, 'ACTIVE', ?, ?, CAST(unixepoch('subsec')*1000 AS INTEGER))`,
		id, nodeID, generation, string(kind), path, digest); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.insertRevision", "insert revision: %v", err)
	}

	revision := &Revision{
		ID:            id,
		NodeID:        nodeID,
		Generation:    generation,
		Kind:          kind,
		State:         StateActive,
		ContentPath:   path,
		ContentSHA256: digest,
	}
	if err := tx.QueryRowContext(ctx,
		`SELECT created_at_ms FROM config_revisions WHERE id = ?`, id).Scan(&revision.CreatedAtMs); err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.insertRevision", "read revision timestamp: %v", err)
	}
	return revision, nil
}

// findRevisionTx returns the revision of a node, generation, and kind, if one
// exists.
func findRevisionTx(ctx context.Context, tx *sql.Tx, nodeID string, generation int64, kind Kind) (*Revision, error) {
	var revision Revision
	var kindValue, state string
	err := tx.QueryRowContext(ctx, `
		SELECT id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions WHERE node_id = ? AND generation = ? AND kind = ?`,
		nodeID, generation, string(kind)).Scan(
		&revision.ID, &revision.Generation, &kindValue, &state,
		&revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.findRevision", "read revision: %v", err)
	}
	revision.NodeID = nodeID
	revision.Kind = Kind(kindValue)
	revision.State = State(state)
	return &revision, nil
}

// Inspect classifies the recovery state of a node: what is on disk, what the
// database records, and whether they agree.
//
// The scan is deliberately strict. Any recovery file whose name does not
// parse, or whose content does not match its embedded digest, makes the
// state a conflict: recovery must never adopt a file it cannot verify.
func (s *Store) Inspect(ctx context.Context, nodeID string) (Inspection, error) {
	const op = "config.Store.Inspect"
	if err := validateNodeID(nodeID); err != nil {
		return Inspection{}, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}

	active, err := findLatestRevision(ctx, s.db, nodeID, KindRecovery)
	if err != nil {
		return Inspection{}, err
	}

	nodeDir := filepath.Join(s.dir, nodeID)
	entries, err := os.ReadDir(nodeDir)
	if os.IsNotExist(err) {
		if active == nil {
			return Inspection{Status: InspectEmpty}, nil
		}
		return Inspection{
			Status: InspectConflict,
			Active: active,
			Detail: "the revision file recorded in the database is missing",
		}, nil
	}
	if err != nil {
		return Inspection{}, core.NewErrorf(core.ErrUnavailable, op, "read node directory: %v", err)
	}

	var latest *CandidateFile
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			continue
		}
		if strings.HasPrefix(name, tmpPrefix) {
			// An orphaned candidate from an interrupted checkpoint. It was
			// never published, so it carries no authority.
			continue
		}
		match := revisionNamePattern.FindStringSubmatch(name)
		if match == nil {
			return Inspection{
				Status: InspectConflict,
				Active: active,
				Detail: fmt.Sprintf("unexpected file %q in the revision directory", name),
			}, nil
		}
		if match[1] != KindRecovery.filePrefix() {
			continue
		}
		generation, err := strconv.ParseInt(match[2], 10, 64)
		if err != nil {
			return Inspection{
				Status: InspectConflict,
				Active: active,
				Detail: fmt.Sprintf("unparsable generation in file %q", name),
			}, nil
		}
		path := filepath.Join(nodeDir, name)
		digest, err := digestFile(path)
		if err != nil {
			return Inspection{}, core.NewErrorf(core.ErrUnavailable, op, "read revision file: %v", err)
		}
		if digest != match[3] {
			return Inspection{
				Status: InspectConflict,
				Active: active,
				Detail: fmt.Sprintf("file %q does not match its recorded digest", name),
			}, nil
		}
		candidate := &CandidateFile{
			NodeID:     nodeID,
			Generation: generation,
			Kind:       KindRecovery,
			Path:       path,
			SHA256:     digest,
		}
		if latest == nil || generation > latest.Generation {
			latest = candidate
		}
	}

	switch {
	case latest == nil && active == nil:
		return Inspection{Status: InspectEmpty}, nil
	case latest == nil && active != nil:
		return Inspection{
			Status: InspectConflict,
			Active: active,
			Detail: "the revision file recorded in the database is missing",
		}, nil
	case active == nil:
		return Inspection{Status: InspectAdoptable, Candidate: latest}, nil
	case latest.Generation == active.Generation && latest.SHA256 == active.ContentSHA256:
		return Inspection{Status: InspectConsistent, Active: active}, nil
	case latest.Generation > active.Generation:
		return Inspection{Status: InspectAdoptable, Active: active, Candidate: latest}, nil
	default:
		return Inspection{
			Status: InspectConflict,
			Active: active,
			Detail: fmt.Sprintf("revision file generation %d does not match the database generation %d",
				latest.Generation, active.Generation),
		}, nil
	}
}

// Adopt records an adoptable file as the active revision. It is the recovery
// operation for a crash between the atomic rename and the database commit.
//
// Adopt still requires a current lease and the matching desired generation:
// an orphaned file from an older generation is never adopted, because the
// caller must re-render from the current desired state instead.
func (s *Store) Adopt(ctx context.Context, lease *coordination.Lease, candidate CandidateFile) (*Revision, error) {
	const op = "config.Store.Adopt"
	if lease == nil {
		return nil, core.NewError(core.ErrInvalidArgument, op, "lease is required")
	}
	if err := s.validateCandidate(candidate); err != nil {
		return nil, core.NewErrorf(core.ErrInvalidArgument, op, "%v", err)
	}

	var revision *Revision
	err := database.WithImmediateTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := lease.AssertCurrent(tx, candidate.Generation); err != nil {
			return err
		}

		existing, err := findRevisionTx(ctx, tx, candidate.NodeID, candidate.Generation, candidate.Kind)
		if err != nil {
			return err
		}
		if existing != nil {
			if existing.ContentSHA256 != candidate.SHA256 {
				return core.NewErrorf(ErrRevisionConflict, op,
					"generation %d already has revision %s with a different digest", candidate.Generation, existing.ID)
			}
			revision = existing
			return nil
		}

		revision, err = insertRevisionTx(ctx, tx, candidate.NodeID, candidate.Generation, candidate.Kind, candidate.Path, candidate.SHA256)
		return err
	})
	if err != nil {
		return nil, err
	}
	return revision, nil
}

// validateCandidate makes sure an adopted path is a well-formed revision file
// inside the store, so a caller-supplied path cannot point elsewhere.
func (s *Store) validateCandidate(candidate CandidateFile) error {
	if err := validateNodeID(candidate.NodeID); err != nil {
		return err
	}
	if candidate.Generation < 0 {
		return errors.New("generation must not be negative")
	}
	if !candidate.Kind.valid() {
		return fmt.Errorf("kind %q is not allowed", candidate.Kind)
	}
	nodeDir := filepath.Join(s.dir, candidate.NodeID)
	if filepath.Dir(candidate.Path) != nodeDir {
		return errors.New("candidate path is outside the node revision directory")
	}
	match := revisionNamePattern.FindStringSubmatch(filepath.Base(candidate.Path))
	if match == nil {
		return errors.New("candidate file name is not a revision name")
	}
	if match[3] != candidate.SHA256 {
		return errors.New("candidate digest does not match its file name")
	}
	digest, err := digestFile(candidate.Path)
	if err != nil {
		return fmt.Errorf("read candidate: %w", err)
	}
	if digest != candidate.SHA256 {
		return errors.New("candidate content does not match its digest")
	}
	return nil
}

// findLatestRevision returns the newest revision of a node and kind.
func findLatestRevision(ctx context.Context, db *sql.DB, nodeID string, kind Kind) (*Revision, error) {
	var revision Revision
	var kindValue, state string
	err := db.QueryRowContext(ctx, `
		SELECT id, node_id, generation, kind, state, content_path, content_sha256, created_at_ms
		FROM config_revisions WHERE node_id = ? AND kind = ?
		ORDER BY generation DESC LIMIT 1`, nodeID, string(kind)).Scan(
		&revision.ID, &revision.NodeID, &revision.Generation, &kindValue, &state,
		&revision.ContentPath, &revision.ContentSHA256, &revision.CreatedAtMs)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewErrorf(core.ErrUnavailable, "config.findLatestRevision", "read revision: %v", err)
	}
	revision.Kind = Kind(kindValue)
	revision.State = State(state)
	return &revision, nil
}

// digestFile returns the hex sha256 of a file.
func digestFile(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]), nil
}
