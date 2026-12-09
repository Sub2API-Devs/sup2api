-- moderation 0014: moderation 0.16.0 (CONTRACTS §72.18): the binding
-- decides how a request is moderated.
--
-- Expand only and idempotent: 0.15.x nodes run on the same tables during a
-- rolling upgrade. Every 0.15.x statement on flow_groups, flow_accounts and
-- config_state names its columns or upserts flow_id alone, so they ignore
-- these (a 0.15.x insert takes the defaults).
--
--   mode        post = moderated in the background (the request is sent at
--               once), pre = moderated first, a hit refuses the request.
--   sim_mode    the similarity block of the binding: off | shadow | enforce
--               (0.16.0 stores it only).
--   sample_rate the share (percent) of post requests moderated; pre requests
--               are always moderated. It was the flow spec's sample_rate.
--
-- The plugin's settings, and so the old global mode, are not readable here:
-- the first 0.16.0 node to start fills mode from it (enforce -> pre) and
-- sample_rate from the published spec of each binding's flow, once, and
-- marks config_state.binding_mode_converted (upgrade.go). It also copies the
-- Jev default question set of the settings into the auditors that used it
-- (jev_defaults_copied).

-- Metadata only (no rewrite: constant defaults). Fail fast rather than queue
-- behind a long query (0012 has the reason).
SET LOCAL lock_timeout = '10s';

ALTER TABLE plg_moderation__flow_groups
    ADD COLUMN IF NOT EXISTS mode        text    NOT NULL DEFAULT 'post',
    ADD COLUMN IF NOT EXISTS sim_mode    text    NOT NULL DEFAULT 'off',
    ADD COLUMN IF NOT EXISTS sample_rate integer NOT NULL DEFAULT 100;
ALTER TABLE plg_moderation__flow_accounts
    ADD COLUMN IF NOT EXISTS mode        text    NOT NULL DEFAULT 'post',
    ADD COLUMN IF NOT EXISTS sim_mode    text    NOT NULL DEFAULT 'off',
    ADD COLUMN IF NOT EXISTS sample_rate integer NOT NULL DEFAULT 100;

ALTER TABLE plg_moderation__flow_groups DROP CONSTRAINT IF EXISTS plg_moderation__flow_groups_mode_check;
ALTER TABLE plg_moderation__flow_groups ADD CONSTRAINT plg_moderation__flow_groups_mode_check CHECK (mode IN ('post', 'pre'));
ALTER TABLE plg_moderation__flow_groups DROP CONSTRAINT IF EXISTS plg_moderation__flow_groups_sim_mode_check;
ALTER TABLE plg_moderation__flow_groups ADD CONSTRAINT plg_moderation__flow_groups_sim_mode_check CHECK (sim_mode IN ('off', 'shadow', 'enforce'));
ALTER TABLE plg_moderation__flow_groups DROP CONSTRAINT IF EXISTS plg_moderation__flow_groups_sample_rate_check;
ALTER TABLE plg_moderation__flow_groups ADD CONSTRAINT plg_moderation__flow_groups_sample_rate_check CHECK (sample_rate BETWEEN 0 AND 100);
ALTER TABLE plg_moderation__flow_accounts DROP CONSTRAINT IF EXISTS plg_moderation__flow_accounts_mode_check;
ALTER TABLE plg_moderation__flow_accounts ADD CONSTRAINT plg_moderation__flow_accounts_mode_check CHECK (mode IN ('post', 'pre'));
ALTER TABLE plg_moderation__flow_accounts DROP CONSTRAINT IF EXISTS plg_moderation__flow_accounts_sim_mode_check;
ALTER TABLE plg_moderation__flow_accounts ADD CONSTRAINT plg_moderation__flow_accounts_sim_mode_check CHECK (sim_mode IN ('off', 'shadow', 'enforce'));
ALTER TABLE plg_moderation__flow_accounts DROP CONSTRAINT IF EXISTS plg_moderation__flow_accounts_sample_rate_check;
ALTER TABLE plg_moderation__flow_accounts ADD CONSTRAINT plg_moderation__flow_accounts_sample_rate_check CHECK (sample_rate BETWEEN 0 AND 100);

-- The one-time conversions of 0.16.0 ran (upgrade.go). 0.15.x does not read
-- config_state with a star.
ALTER TABLE plg_moderation__config_state
    ADD COLUMN IF NOT EXISTS binding_mode_converted boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS jev_defaults_copied    boolean NOT NULL DEFAULT false;
