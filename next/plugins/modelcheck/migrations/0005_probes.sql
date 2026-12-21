-- modelcheck 0005: interactive diagnostic probes (0.3.7).
-- Each row tracks one per-(account, model) probe started from the console's
-- interactive verification modal so any cluster node can poll or cancel it;
-- rows older than probeRetention (1 hour) are trimmed when new probes start.

CREATE TABLE IF NOT EXISTS plg_modelcheck__probes (
    id         bigserial   PRIMARY KEY,
    account_id bigint      NOT NULL,
    model      text        NOT NULL,
    verifier   text        NOT NULL DEFAULT '',
    protocol   text        NOT NULL DEFAULT '',
    state      text        NOT NULL,
    latency_ms bigint      NOT NULL DEFAULT 0,
    detail     jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS plg_modelcheck__probes_account_idx ON plg_modelcheck__probes (account_id, id);
