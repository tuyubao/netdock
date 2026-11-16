-- Archived users retain their history but must not reserve a login name.
DROP INDEX idx_users_username_active;
CREATE UNIQUE INDEX idx_users_username_active
    ON users(username COLLATE NOCASE)
    WHERE username IS NOT NULL AND archived_at_ms IS NULL;
