ALTER TABLE user_credentials ADD COLUMN assigned INTEGER NOT NULL DEFAULT 1
    CHECK (assigned IN (0,1));
