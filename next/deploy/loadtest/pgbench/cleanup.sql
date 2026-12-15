-- Removes everything setup.sql and the runs created (ids 900001..999999).
--   psql "$PGURL" -f cleanup.sql
\set ON_ERROR_STOP on
BEGIN;
DELETE FROM events WHERE type IN ('usage.recorded', 'balance.changed')
  AND (payload->>'user_id')::bigint BETWEEN 900001 AND 999999;
DELETE FROM balance_ledger WHERE user_id BETWEEN 900001 AND 999999;
DELETE FROM usage_logs WHERE user_id BETWEEN 900001 AND 999999;
DELETE FROM api_keys WHERE id BETWEEN 900001 AND 999999;
DELETE FROM user_balances WHERE user_id BETWEEN 900001 AND 999999;
DELETE FROM users WHERE id BETWEEN 900001 AND 999999;
DELETE FROM groups WHERE id = 900001;
COMMIT;
