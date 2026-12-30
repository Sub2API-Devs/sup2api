CREATE TABLE users (
    id BIGSERIAL PRIMARY KEY,
    username VARCHAR(128) NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    role VARCHAR(32) NOT NULL DEFAULT 'admin',
    status VARCHAR(16) NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE casbin_rule (
    id BIGSERIAL PRIMARY KEY,
    ptype VARCHAR(16) NOT NULL DEFAULT '',
    v0 VARCHAR(128) NOT NULL DEFAULT '',
    v1 VARCHAR(128) NOT NULL DEFAULT '',
    v2 VARCHAR(128) NOT NULL DEFAULT '',
    v3 VARCHAR(128) NOT NULL DEFAULT '',
    v4 VARCHAR(128) NOT NULL DEFAULT '',
    v5 VARCHAR(128) NOT NULL DEFAULT ''
);

CREATE UNIQUE INDEX idx_casbin_rule_unique ON casbin_rule (ptype, v0, v1, v2, v3, v4, v5);

-- status is what the last calls showed (active, rate_limited, auth_expired, error). It never blocks a call.
CREATE TABLE accounts (
    id BIGSERIAL PRIMARY KEY,
    name VARCHAR(255) NOT NULL DEFAULT '',
    auth_type VARCHAR(32) NOT NULL DEFAULT 'grok_oauth',
    email VARCHAR(255) NOT NULL DEFAULT '',
    credentials_enc BYTEA NOT NULL,
    proxy_enc BYTEA NULL,
    proxy_display VARCHAR(512) NOT NULL DEFAULT '',
    token_expires_at TIMESTAMPTZ NULL,
    status VARCHAR(32) NOT NULL DEFAULT 'active',
    status_reason TEXT NOT NULL DEFAULT '',
    total_requests BIGINT NOT NULL DEFAULT 0,
    last_used_at TIMESTAMPTZ NULL,
    last_error TEXT NOT NULL DEFAULT '',
    last_error_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    user_id VARCHAR(255) NOT NULL DEFAULT '',
    principal_type VARCHAR(64) NOT NULL DEFAULT '',
    principal_id VARCHAR(255) NOT NULL DEFAULT '',
    team_id VARCHAR(255) NOT NULL DEFAULT '',
    plan_type VARCHAR(64) NOT NULL DEFAULT '',
    agent_id VARCHAR(64) NOT NULL DEFAULT '',
    base_url VARCHAR(512) NOT NULL DEFAULT '',
    client_version VARCHAR(64) NOT NULL DEFAULT '',
    client_identifier VARCHAR(128) NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',

    quota_window_key VARCHAR(32) NOT NULL DEFAULT '',
    quota_used_percent DOUBLE PRECISION NULL,
    quota_reset_at TIMESTAMPTZ NULL,
    monthly_limit_cents BIGINT NULL,
    monthly_used_cents BIGINT NULL,
    prepaid_balance_cents BIGINT NULL,
    period_start TIMESTAMPTZ NULL,
    period_end TIMESTAMPTZ NULL,
    billing_updated_at TIMESTAMPTZ NULL
);

CREATE INDEX idx_accounts_status ON accounts (status);
CREATE INDEX idx_accounts_email ON accounts (email);
CREATE INDEX idx_accounts_user_id ON accounts (user_id);
CREATE INDEX idx_accounts_token_expires_at ON accounts (token_expires_at);
-- Two accounts with one agent would look like one client on two logins.
CREATE UNIQUE INDEX idx_accounts_agent_id ON accounts (agent_id) WHERE agent_id <> '';

CREATE TABLE api_keys (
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

CREATE INDEX idx_api_keys_kind_account_id ON api_keys (kind, account_id);

CREATE TABLE hub_settings (
    id INT PRIMARY KEY,
    settings_json JSONB NOT NULL DEFAULT '{}'::jsonb,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
