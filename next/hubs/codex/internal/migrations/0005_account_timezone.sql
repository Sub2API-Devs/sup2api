-- Two steps: accounts that exist get the time zone they already send, Etc/UTC, and only later ones default to 'proxy'.
ALTER TABLE gpt_accounts ADD COLUMN IF NOT EXISTS timezone VARCHAR(64) NOT NULL DEFAULT 'Etc/UTC';
ALTER TABLE gpt_accounts ALTER COLUMN timezone SET DEFAULT 'proxy';
ALTER TABLE gpt_accounts
    ADD COLUMN IF NOT EXISTS proxy_timezone VARCHAR(64) NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS proxy_timezone_fp VARCHAR(16) NOT NULL DEFAULT '';
