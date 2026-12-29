-- Exits once used by a banned account. Rows outlive the account and its proxy, so there is no foreign key.
CREATE TABLE IF NOT EXISTS tainted_egress (
    id BIGSERIAL PRIMARY KEY,
    ip VARCHAR(64) NOT NULL DEFAULT '',
    proxy_fp VARCHAR(512) NOT NULL DEFAULT '',
    source_account_id BIGINT NOT NULL,
    ban_code VARCHAR(64) NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_tainted_egress_unique
    ON tainted_egress (ip, proxy_fp, source_account_id);
