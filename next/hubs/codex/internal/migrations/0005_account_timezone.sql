-- Accounts that exist already keep sending Etc/UTC; new ones follow their proxy.
ALTER TABLE gpt_accounts
    ADD COLUMN IF NOT EXISTS timezone VARCHAR(64) NOT NULL DEFAULT 'Etc/UTC',
    ADD COLUMN IF NOT EXISTS proxy_timezone VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS proxy_timezone_fp VARCHAR(16) NOT NULL DEFAULT '';
ALTER TABLE gpt_accounts ALTER COLUMN timezone SET DEFAULT 'proxy';
