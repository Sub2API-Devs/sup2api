-- moderation 0016: moderation 0.16.1 removes the similarity block (CONTRACTS
-- §72.19): its daily stop-shingle rebuild in cleanup ran the nodes out of
-- memory. This drops its tables, the two partial indexes of events and its
-- columns of events and stats_hourly. The exact verdict cache is unchanged:
-- events.replayed/cached, config_state.cache_epoch, stats_hourly.replayed/
-- cache_skipped and the bindings' sim_mode (always written its default) stay.
--
-- Contract, not expand: this breaks the expand-only rule of CONTRACTS §36,
-- accepted by the user on 2026-12-15. During the rolling upgrade a 0.16.0
-- node still running writes sim_hit/sim_conflict on every event and sim_* on
-- every stats upsert: those writes fail until the node switches to 0.16.1
-- (the requests themselves pass or are refused as before). Release at a quiet
-- hour and check every node switched.
--
-- Idempotent (IF EXISTS). Fail fast rather than queue behind a long query
-- (0012 has the reason).
SET LOCAL lock_timeout = '10s';

DROP TABLE IF EXISTS "plg_moderation__sim_entries";
DROP TABLE IF EXISTS "plg_moderation__sim_negatives";
DROP TABLE IF EXISTS "plg_moderation__sim_stop_shingles";

DROP INDEX IF EXISTS "plg_moderation__events_sim_hit_idx";
DROP INDEX IF EXISTS "plg_moderation__events_sim_conflict_idx";

ALTER TABLE "plg_moderation__events"
    DROP COLUMN IF EXISTS "sim_hit",
    DROP COLUMN IF EXISTS "sim_conflict";
ALTER TABLE "plg_moderation__stats_hourly"
    DROP COLUMN IF EXISTS "sim_block",
    DROP COLUMN IF EXISTS "sim_review",
    DROP COLUMN IF EXISTS "sim_shadow",
    DROP COLUMN IF EXISTS "sim_conflict";
