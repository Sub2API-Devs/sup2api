CREATE TABLE IF NOT EXISTS users (
    id BIGSERIAL PRIMARY KEY,
    username VARCHAR(128) NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role VARCHAR(32) NOT NULL DEFAULT 'admin',
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS casbin_rule (
    id BIGSERIAL PRIMARY KEY,
    ptype VARCHAR(16) NOT NULL DEFAULT '',
    v0 VARCHAR(128) NOT NULL DEFAULT '',
    v1 VARCHAR(128) NOT NULL DEFAULT '',
    v2 VARCHAR(128) NOT NULL DEFAULT '',
    v3 VARCHAR(128) NOT NULL DEFAULT '',
    v4 VARCHAR(128) NOT NULL DEFAULT '',
    v5 VARCHAR(128) NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_casbin_rule_unique
    ON casbin_rule (ptype, v0, v1, v2, v3, v4, v5);

CREATE TABLE IF NOT EXISTS accounts (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(255) NOT NULL DEFAULT '',
    auth_type VARCHAR(32) NOT NULL DEFAULT 'google_oauth',
    email VARCHAR(255) NOT NULL DEFAULT '',
    subject_id VARCHAR(128) NOT NULL DEFAULT '',
    plan_type VARCHAR(64) NOT NULL DEFAULT '',
    plan_label VARCHAR(128) NOT NULL DEFAULT '',
    project_id VARCHAR(128) NOT NULL DEFAULT '',
    credentials_enc BYTEA NOT NULL,
    proxy_enc BYTEA NULL,
    proxy_display VARCHAR(512) NOT NULL DEFAULT '',
    token_expires_at TIMESTAMPTZ NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    status_reason TEXT NOT NULL DEFAULT '',
    ban_code VARCHAR(64) NOT NULL DEFAULT '',
    verify_url TEXT NOT NULL DEFAULT '',
    appeal_url TEXT NOT NULL DEFAULT '',
    weekly_reset_unix BIGINT NOT NULL DEFAULT 0,
    quota_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    egress_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    total_requests BIGINT NOT NULL DEFAULT 0,
    last_used_at TIMESTAMPTZ NULL,
    last_error TEXT NOT NULL DEFAULT '',
    last_error_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_accounts_status ON accounts (status);
CREATE INDEX IF NOT EXISTS idx_accounts_email ON accounts (email);
CREATE INDEX IF NOT EXISTS idx_accounts_plan_type ON accounts (plan_type);
CREATE INDEX IF NOT EXISTS idx_accounts_weekly_reset_unix ON accounts (weekly_reset_unix);

CREATE TABLE IF NOT EXISTS api_keys (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(128) NOT NULL DEFAULT '',
    kind VARCHAR(16) NOT NULL,
    account_id BIGINT NULL REFERENCES accounts(id) ON DELETE CASCADE,
    key_prefix VARCHAR(32) NOT NULL,
    key_hash CHAR(64) NOT NULL UNIQUE,
    key_enc BYTEA NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    last_used_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_api_keys_kind_account_id ON api_keys (kind, account_id);

CREATE TABLE IF NOT EXISTS hub_settings (
    id INT PRIMARY KEY,
    settings_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
