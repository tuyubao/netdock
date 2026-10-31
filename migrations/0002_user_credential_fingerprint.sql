-- NetDock Phase 1 schema, migration 0002.
--
-- Task 7 amendment, approved 2026-10-31 (see the Task 7 acceptance note in
-- the implementation plan and ARCHITECTURE_DESIGN.md section 5.4.3).
--
-- The credential content comparison axis joins the existing sync_state
-- machine without touching it:
--
--   * credential_fingerprint holds the HMAC-SHA-256 fingerprint of the
--     desired credential, keyed with a purpose-isolated key derived from the
--     master key. It is sensitive material: it must never appear in logs or
--     audit records.
--   * credential_verified says what the fingerprint comparison can claim:
--       UNKNOWN       no comparison basis exists (the default);
--       UNVERIFIABLE  a fresh runtime observation happened, but the current
--                     core API redacts credentials, so content equality
--                     cannot be checked;
--       VERIFIED      a trustworthy actual credential comparison succeeded.
--                     Task 7 never writes it, because no such evidence
--                     source exists yet.
--
-- The sync_state CHECK constraint of migration 0001 stays exactly as it was.
--
-- This migration is forward-only and compatible with existing data: the new
-- columns are nullable / defaulted, and pre-existing rows land on UNKNOWN.

ALTER TABLE user_credentials ADD COLUMN credential_fingerprint TEXT;

ALTER TABLE user_credentials ADD COLUMN credential_verified TEXT NOT NULL DEFAULT 'UNKNOWN'
    CHECK (credential_verified IN ('VERIFIED','UNKNOWN','UNVERIFIABLE'));
