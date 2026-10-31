-- NetDock Phase 1 schema, migration 0003.
--
-- Task 9 review amendment: the core epoch identity must not be a
-- wall-clock derived start time. The identity is the triple
-- (pid, boot_id, process_start_ticks), where process_start_ticks is the raw
-- starttime field of /proc/<pid>/stat. A system clock adjustment therefore
-- cannot look like a process restart, and a fresh boot with the same start
-- ticks is still detected through boot_id.
--
-- Existing rows keep NULL in both columns and the epoch manager falls back
-- to the previous pid + process_started_ms comparison for them, so the
-- migration is forward-only and compatible with existing data. The ledger,
-- cursor and gap semantics are unchanged.

ALTER TABLE core_epochs ADD COLUMN boot_id TEXT;

ALTER TABLE core_epochs ADD COLUMN process_start_ticks INTEGER;
