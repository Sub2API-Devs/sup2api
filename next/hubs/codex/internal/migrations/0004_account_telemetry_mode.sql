ALTER TABLE gpt_accounts
    ADD COLUMN IF NOT EXISTS telemetry_mode VARCHAR(16) NOT NULL DEFAULT 'inherit';
