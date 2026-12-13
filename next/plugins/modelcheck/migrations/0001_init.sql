-- modelcheck 0001: model verification.
-- Runs as the plugin's database role in the core's schema: every table,
-- index and constraint is named plg_modelcheck__<name> (CONTRACTS §130).

-- The configuration document (rules.Config), one row.
CREATE TABLE IF NOT EXISTS plg_modelcheck__configs (
    id         smallint    NOT NULL DEFAULT 1,
    version    bigint      NOT NULL DEFAULT 1,
    config     jsonb       NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT plg_modelcheck__configs_pkey PRIMARY KEY (id),
    CONSTRAINT plg_modelcheck__configs_id_check CHECK (id = 1)
);

-- The latest verification of an (account, model).
-- state: matched | mismatched | running | error.
CREATE TABLE IF NOT EXISTS plg_modelcheck__results (
    account_id         bigint           NOT NULL,
    model              text             NOT NULL,
    verifier           text             NOT NULL,
    protocol           text             NOT NULL DEFAULT '',
    state              text             NOT NULL,
    top_model          text             NOT NULL DEFAULT '',
    top_probability    double precision NOT NULL DEFAULT 0,
    probability_status text             NOT NULL DEFAULT '',
    top_candidates     jsonb            NOT NULL DEFAULT '[]'::jsonb,
    rounds_completed   integer          NOT NULL DEFAULT 0,
    message            text             NOT NULL DEFAULT '',
    checked_at         timestamptz,
    updated_at         timestamptz      NOT NULL DEFAULT now(),
    CONSTRAINT plg_modelcheck__results_pkey PRIMARY KEY (account_id, model)
);
CREATE INDEX IF NOT EXISTS plg_modelcheck__results_state_idx ON plg_modelcheck__results (state);
