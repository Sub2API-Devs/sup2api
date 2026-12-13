-- Fixture for hot_full.sql (#50, design §6.3 step 1). Run once on a database
-- that already has the core schema (a fresh database migrated by the core, a
-- Supabase branch, a staging instance) — never on production:
--
--   psql "$PGURL" -v users=64 -f setup.sql
--
-- Creates :users load-test users (ids 900001..900000+:users), one API key and
-- one balance row per user, and one account group, all with ids far above the
-- normal ranges so they are easy to find and remove (cleanup.sql). Re-running
-- resets their balances and usage.
\set ON_ERROR_STOP on
\if :{?users}
\else
  \set users 64
\endif

BEGIN;
DELETE FROM balance_ledger WHERE user_id BETWEEN 900001 AND 999999;
DELETE FROM events WHERE type IN ('usage.recorded', 'balance.changed')
  AND (payload->>'user_id')::bigint BETWEEN 900001 AND 999999;
DELETE FROM usage_logs WHERE user_id BETWEEN 900001 AND 999999;

INSERT INTO groups (id, name) VALUES (900001, 'loadtest')
  ON CONFLICT (id) DO NOTHING;

INSERT INTO users (id, email, password_hash)
SELECT 900000 + g, 'loadtest' || g || '@loadtest.invalid', '!'
FROM generate_series(1, :users) g
ON CONFLICT (id) DO NOTHING;

INSERT INTO api_keys (id, user_id, group_id, name, key_prefix, key_hash)
SELECT 900000 + g, 900000 + g, 900001, 'loadtest', 'sk-lt', md5('loadtest-' || g)
FROM generate_series(1, :users) g
ON CONFLICT (id) DO UPDATE SET quota_used = 0;

-- A large starting balance: the bill statement never checks a floor, so the
-- run only needs the arithmetic to stay inside numeric(20,8).
INSERT INTO user_balances (user_id, balance)
SELECT 900000 + g, 1000000 FROM generate_series(1, :users) g
ON CONFLICT (user_id) DO UPDATE SET balance = EXCLUDED.balance, updated_at = now();
COMMIT;

SELECT count(*) AS loadtest_users FROM users WHERE id BETWEEN 900001 AND 999999;
