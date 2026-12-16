-- modelcheck 0003: the vote of the rounds and the history (0.3.0).
-- A round judges the claim only when its top candidate has a calibrated
-- probability of at least 75%; the verdict is the majority of the rounds
-- run, else low_confidence (state: matched | mismatched | low_confidence |
-- insufficient | running | error). rounds_planned is how many rounds ran,
-- votes_* how many of them matched or mismatched (the others had too low a
-- confidence). reference_built_at is the built_at of the reference data the
-- answers were scored with (built into the plugin since 0.3.0).

ALTER TABLE plg_modelcheck__results
    ADD COLUMN IF NOT EXISTS rounds_planned     integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS votes_matched      integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS votes_mismatched   integer NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS reference_built_at text    NOT NULL DEFAULT '';

-- The last verifications of an (account, model), the newest
-- runRetention (5) kept: the verdict (summary) and what every round sent
-- and got (rounds: the challenges' expected counts, the answers cut to
-- 64 KiB each, the probes' status, error and finish reason, the detector's
-- diagnostics, each round's decision and top candidate).
CREATE TABLE IF NOT EXISTS plg_modelcheck__runs (
    id                 bigserial   PRIMARY KEY,
    account_id         bigint      NOT NULL,
    model              text        NOT NULL,
    state              text        NOT NULL,
    reference_built_at text        NOT NULL DEFAULT '',
    summary            jsonb       NOT NULL DEFAULT '{}'::jsonb,
    rounds             jsonb       NOT NULL DEFAULT '[]'::jsonb,
    checked_at         timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS plg_modelcheck__runs_pair_idx ON plg_modelcheck__runs (account_id, model, id);
