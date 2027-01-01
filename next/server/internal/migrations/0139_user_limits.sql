-- Caps of a user over all of its API keys together (CONTRACTS §60.1):
-- requests and tokens per minute and requests in flight, 0 = unlimited.
--
-- users.max_concurrency exists since 0001 with the default 5, and nothing has
-- read it since the limit per user was dropped (2026-10-27): every user holds
-- a 5 nobody chose, or a value long out of force. It is cleared once, before
-- the column that marks this migration as done is added, so running the file
-- again keeps what administrators set since.
DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                   WHERE table_schema = current_schema() AND table_name = 'users' AND column_name = 'rpm_limit') THEN
        UPDATE users SET max_concurrency = 0;
    END IF;
END $$;

ALTER TABLE users ALTER COLUMN max_concurrency SET DEFAULT 0;
ALTER TABLE users ADD COLUMN IF NOT EXISTS rpm_limit int    NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN IF NOT EXISTS tpm_limit bigint NOT NULL DEFAULT 0;

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM pg_constraint
                   WHERE conrelid = 'users'::regclass AND conname = 'users_limits_chk') THEN
        ALTER TABLE users ADD CONSTRAINT users_limits_chk
            CHECK (rpm_limit >= 0 AND tpm_limit >= 0 AND max_concurrency >= 0);
    END IF;
END $$;
