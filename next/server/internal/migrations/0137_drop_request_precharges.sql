-- Drop request_precharges, the reservations cores before thread #50 (0.3.11)
-- wrote before a request went upstream (CONTRACTS §165). No core writes them
-- since; the cores up to 0.3.16 only refunded what was left once it expired
-- (ReleaseExpiredPrecharges, from the settlement retry), which is gone with
-- this migration.
--
-- What is still there is refunded first, the way that release did it
-- (releaseSQL): under the user's balance row lock, a ledger row kind
-- 'refund', ref_type 'precharge', ref_id the request, idempotency key
-- 'precharge_release:{request_id}' - none when that key exists, i.e. the
-- refund was written already - and the balance raised by the amount.
--
-- The release skipped a reservation whose request's usage row was still
-- pending or failed: the old cores released it in the transaction that
-- billed the row. The cores since bill a row without releasing anything, so
-- such a reservation is refunded here too and its row is billed by the
-- settlement retry; its attempts are reset, since the cores before thread
-- #78 also counted the database's failures and left a row that used them up
-- free and unretried (CONTRACTS §63.7).
--
-- The balance cache in Valkey is not touched: it serves the old balance
-- until the user's next ledger row or its TTL (10 minutes), which errs
-- towards refusing, never towards admitting.
--
-- Cores up to 0.3.16 read the table in the settlement retry only (the
-- billing statement never touches it): release with primary-first (no old
-- core runs after the migration). Idempotent: a second run finds no table.

DO $$
DECLARE
    r record;
    after numeric(20,8);
BEGIN
    IF to_regclass('request_precharges') IS NULL THEN
        RETURN;
    END IF;
    FOR r IN SELECT request_id, user_id, amount FROM request_precharges ORDER BY user_id, created_at, request_id LOOP
        IF NOT EXISTS (SELECT 1 FROM balance_ledger WHERE idempotency_key = 'precharge_release:' || r.request_id) THEN
            INSERT INTO user_balances (user_id) VALUES (r.user_id) ON CONFLICT (user_id) DO NOTHING;
            UPDATE user_balances SET balance = balance + r.amount, updated_at = now()
            WHERE user_id = r.user_id
            RETURNING balance INTO after;
            INSERT INTO balance_ledger (user_id, delta, balance_after, kind, ref_type, ref_id, idempotency_key, note)
            VALUES (r.user_id, r.amount, after, 'refund', 'precharge', r.request_id,
                    'precharge_release:' || r.request_id, 'release request precharge');
        END IF;
        UPDATE usage_logs SET billing_detail = billing_detail || '{"attempts": 0}'::jsonb
        WHERE request_id = r.request_id AND billing_status IN ('pending', 'failed');
    END LOOP;
    DROP TABLE request_precharges;
END $$;
