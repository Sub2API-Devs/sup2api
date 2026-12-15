-- moderation 0016: moderation 0.16.1 removes the similarity block (0.16.0,
-- migration 0015) and the exact verdict cache (0.7.x on; 0010 added its
-- columns) (CONTRACTS §72.19, §72.20).
--
-- Drops what they stored: the similarity tables, the similarity columns of
-- events and stats_hourly, and the columns only the verdict cache used:
-- config_state.cache_epoch (its clear counter), events.replayed and
-- stats_hourly.replayed (replayed hits), events.cached (0001, written false
-- since 0.2, read by nothing). stats_hourly.cache_skipped stays: auditor rows
-- count the calls with nothing to send in it (skipped_no_text).
--
-- Not rolling-safe for 0.16.0 (CONTRACTS §36 asks expand-only): a 0.16.0
-- process still running after this file names dropped columns - its event
-- inserts (replayed, cached, sim_hit, sim_conflict), its stats upsert
-- (replayed, sim_*), its config reload (cache_epoch) and its record lists
-- fail until it is replaced by 0.16.1. The owner chose to drop at once
-- (2026-12-15, thread #56); see CHANGELOG 0.16.1 for the window. Idempotent
-- (IF EXISTS).

-- The DROPs take an ACCESS EXCLUSIVE lock (metadata only: no rewrite of
-- events). Fail fast rather than queue behind a long query on events: the
-- gateway's inserts would queue behind this migration in turn. The plugin
-- migrator runs each file in its own transaction, so SET LOCAL ends with it;
-- a timeout rolls the file back, fails the rollout with the active version
-- still serving, and a retry runs the file again.
SET LOCAL lock_timeout = '10s';

-- Their indexes go with the tables.
DROP TABLE IF EXISTS plg_moderation__sim_entries;
DROP TABLE IF EXISTS plg_moderation__sim_negatives;
DROP TABLE IF EXISTS plg_moderation__sim_stop_shingles;

-- The partial indexes of 0015 first (DROP COLUMN would take them anyway).
DROP INDEX IF EXISTS plg_moderation__events_sim_hit_idx;
DROP INDEX IF EXISTS plg_moderation__events_sim_conflict_idx;

ALTER TABLE plg_moderation__events
    DROP COLUMN IF EXISTS sim_hit,
    DROP COLUMN IF EXISTS sim_conflict,
    DROP COLUMN IF EXISTS replayed,
    DROP COLUMN IF EXISTS cached;

ALTER TABLE plg_moderation__stats_hourly
    DROP COLUMN IF EXISTS sim_block,
    DROP COLUMN IF EXISTS sim_review,
    DROP COLUMN IF EXISTS sim_shadow,
    DROP COLUMN IF EXISTS sim_conflict,
    DROP COLUMN IF EXISTS replayed;

ALTER TABLE plg_moderation__config_state
    DROP COLUMN IF EXISTS cache_epoch;
