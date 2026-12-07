-- moderation 0015: moderation 0.16.0, the similarity block (CONTRACTS
-- §72.19; internal/moderation/sim/SCHEMA.md).
--
-- Expand only and idempotent: 0.15.x nodes run on the same tables during a
-- rolling upgrade. Every 0.15.x statement on events and stats_hourly names
-- its columns, so an insert of theirs takes the defaults of the new ones.
--
--   sim_entries        the residuals of hits an auditor or a person judged,
--                      signed (MinHash) for the in-memory LSH index of every
--                      node. PostgreSQL is the authority: the nodes load the
--                      entries of their scopes (the verdict cache's scope:
--                      clear counter, flow, fingerprint) and follow
--                      updated_at. One entry per hit set and scope.
--   sim_negatives      the residuals of similarity blocks a person marked as
--                      false positives.
--   sim_stop_shingles  template shingles, rebuilt every day by cleanup.
--   events.sim_hit     the record was decided by the similarity block.
--   events.sim_conflict the similarity block found the request close to a
--                      blocked one and the auditors passed it.
--   stats_hourly.sim_* the similarity decisions per flow and hour.

-- Metadata only on the existing tables (constant defaults); the two partial
-- indexes of events are empty. Fail fast rather than queue behind a long
-- query (0012 has the reason).
SET LOCAL lock_timeout = '10s';

ALTER TABLE "plg_moderation__events" ADD COLUMN IF NOT EXISTS "sim_hit" boolean NOT NULL DEFAULT false;
ALTER TABLE "plg_moderation__events" ADD COLUMN IF NOT EXISTS "sim_conflict" boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS "plg_moderation__events_sim_hit_idx" ON "plg_moderation__events" ("created_at") WHERE sim_hit;
CREATE INDEX IF NOT EXISTS "plg_moderation__events_sim_conflict_idx" ON "plg_moderation__events" ("created_at") WHERE sim_conflict;

ALTER TABLE "plg_moderation__stats_hourly" ADD COLUMN IF NOT EXISTS "sim_block" bigint NOT NULL DEFAULT 0;
ALTER TABLE "plg_moderation__stats_hourly" ADD COLUMN IF NOT EXISTS "sim_review" bigint NOT NULL DEFAULT 0;
ALTER TABLE "plg_moderation__stats_hourly" ADD COLUMN IF NOT EXISTS "sim_shadow" bigint NOT NULL DEFAULT 0;
ALTER TABLE "plg_moderation__stats_hourly" ADD COLUMN IF NOT EXISTS "sim_conflict" bigint NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS "plg_moderation__sim_entries" (
    "id" bigserial,
    "scope" text NOT NULL,
    "hit_id" text NOT NULL,
    "event_id" bigint,
    "residual" text NOT NULL DEFAULT '',
    "shingles" bytea NOT NULL,
    "residual_count" integer NOT NULL,
    "signature" bytea NOT NULL,
    "categories" text[] NOT NULL DEFAULT '{}',
    "highest_score" double precision NOT NULL DEFAULT 0,
    "strength" text NOT NULL DEFAULT 'auditor',
    "state" text NOT NULL DEFAULT 'active',
    "fp_count" integer NOT NULL DEFAULT 0,
    "created_at" timestamptz NOT NULL DEFAULT now(),
    "updated_at" timestamptz NOT NULL DEFAULT now(),
    "expires_at" timestamptz NOT NULL,
    "last_hit_at" timestamptz,
    PRIMARY KEY ("id"),
    CONSTRAINT "plg_moderation__sim_entries_strength_check" CHECK (strength IN ('auditor', 'confirmed', 'review_only')),
    CONSTRAINT "plg_moderation__sim_entries_state_check" CHECK (state IN ('active', 'deleted'))
);
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_entries_expires_idx" ON "plg_moderation__sim_entries" ("expires_at");
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_entries_event_idx" ON "plg_moderation__sim_entries" ("event_id");
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_entries_scope_updated_idx" ON "plg_moderation__sim_entries" ("scope", "updated_at");
CREATE UNIQUE INDEX IF NOT EXISTS "plg_moderation__sim_entries_scope_hit_idx" ON "plg_moderation__sim_entries" ("scope", "hit_id");

CREATE TABLE IF NOT EXISTS "plg_moderation__sim_negatives" (
    "id" bigserial,
    "scope" text NOT NULL,
    "event_id" bigint,
    "entry_id" bigint,
    "residual" text NOT NULL DEFAULT '',
    "shingles" bytea NOT NULL,
    "signature" bytea NOT NULL,
    "created_at" timestamptz NOT NULL DEFAULT now(),
    "updated_at" timestamptz NOT NULL DEFAULT now(),
    "expires_at" timestamptz NOT NULL,
    PRIMARY KEY ("id")
);
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_negatives_expires_idx" ON "plg_moderation__sim_negatives" ("expires_at");
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_negatives_event_idx" ON "plg_moderation__sim_negatives" ("event_id");
CREATE INDEX IF NOT EXISTS "plg_moderation__sim_negatives_scope_updated_idx" ON "plg_moderation__sim_negatives" ("scope", "updated_at");

CREATE TABLE IF NOT EXISTS "plg_moderation__sim_stop_shingles" (
    "hash" bigint,
    "df" integer NOT NULL,
    "source" text NOT NULL,
    "built_at" timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY ("hash"),
    CONSTRAINT "plg_moderation__sim_stop_shingles_source_check" CHECK (source IN ('df', 'seed'))
);
