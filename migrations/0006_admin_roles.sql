-- NetDock Phase 1.1 schema, migration 0006.
--
-- Multiple administrators with an explicit role. Every pre-existing
-- administrator was created by the bootstrap CLI before roles existed, so the
-- column default makes them OWNER. This is forward-only and compatible with
-- existing data: no row is rewritten, no password or session changes.
--
-- OWNER  manages administrators and all normal operations.
-- ADMIN  performs normal management operations but cannot manage
--        administrators.
-- VIEWER performs authenticated reads only.

ALTER TABLE admins ADD COLUMN role TEXT NOT NULL DEFAULT 'OWNER'
    CHECK (role IN ('OWNER', 'ADMIN', 'VIEWER'));

CREATE INDEX idx_admins_role ON admins(role);
