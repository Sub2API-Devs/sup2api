-- One billed request of #50 (design §3.2, §6.3 step 1): insert a pending usage
-- row the way the settler does, then run the bill statement (billUsageStmt) on
-- it. pgbench runs each statement on its own (autocommit), exactly like the
-- core: the insert and the bill statement are two separate commits, and the
-- balance row lock is held only while the bill statement executes and commits.
--
-- Single hot user (the per-user ceiling X, TPS × 60 × 0.6):
--   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=1 -f hot_full.sql "$PGURL"
-- 64 different users (the global commit ceiling):
--   pgbench -n -c 64 -j 8 -T 60 -D ulo=1 -D uhi=64 -f hot_full.sql "$PGURL"
--
-- Needs setup.sql first. Keep this statement in step with
-- server/internal/billing/bill_usage.go when that changes.
\set uid 900000 + random(:ulo, :uhi)
\set micro random(1, 2000)

INSERT INTO usage_logs (request_id, user_id, api_key_id, group_id, protocol, endpoint,
                        model, status_code, success, input_tokens, output_tokens,
                        total_cost, billing_status)
VALUES ('lt-' || gen_random_uuid(), :uid, :uid, 900001, 'openai.chat', '/v1/chat/completions',
        'loadtest-model', 200, true, 1000, 200, :micro / 1000000.0, 'pending')
RETURNING id AS usage_id \gset

WITH billed AS (
    UPDATE usage_logs u
    SET billing_status = CASE WHEN false THEN 'reserved' ELSE 'billed' END,
        total_cost     = COALESCE(NULL::numeric, u.total_cost),
        base_cost      = COALESCE(NULL::numeric, u.base_cost),
        billing_detail = COALESCE(NULL::jsonb,   u.billing_detail),
        matched_tier   = COALESCE(NULL::varchar, u.matched_tier),
        expr_hash      = COALESCE(NULL::varchar, u.expr_hash)
    WHERE u.id = :usage_id AND u.billing_status IN ('pending', 'failed')
    RETURNING u.id, u.request_id, u.user_id, u.total_cost, u.billing_status
), bal AS (
    INSERT INTO user_balances AS b (user_id, balance)
    SELECT r.user_id, -r.total_cost FROM billed r WHERE r.total_cost > 0
    ON CONFLICT (user_id) DO UPDATE SET balance = b.balance + EXCLUDED.balance, updated_at = now()
    RETURNING b.user_id, b.balance
), led AS (
    INSERT INTO balance_ledger (user_id, delta, balance_after, kind, ref_type, ref_id,
        idempotency_key, operator_id, plugin_key, note)
    SELECT r.user_id, -r.total_cost, b.balance, 'usage', 'usage', r.request_id,
        'usage:' || r.request_id, NULL, NULL, ''
    FROM billed r JOIN bal b ON b.user_id = r.user_id
    RETURNING id, user_id, delta, balance_after
), ps AS (
    INSERT INTO pending_settlements (plugin_key, ref_id, usage_log_id, account_id, next_check_at, deadline_at, task_public_id)
    SELECT ''::varchar, ''::varchar, r.id, NULL::bigint, NULL::timestamptz, NULL::timestamptz, NULLIF('', '')
    FROM billed r WHERE r.billing_status = 'reserved'
    ON CONFLICT (plugin_key, ref_id) DO NOTHING
    RETURNING id
), ev AS (
    INSERT INTO events (type, payload)
    SELECT 'usage.recorded', jsonb_build_object('request_id', r.request_id, 'user_id', r.user_id, 'billing_status', r.billing_status) FROM billed r
    UNION ALL
    SELECT 'balance.changed', jsonb_build_object('user_id', l.user_id, 'ledger_id', l.id,
        'delta', trim_scale(l.delta)::text, 'balance_after', trim_scale(l.balance_after)::text, 'kind', 'usage')
    FROM led l
)
SELECT EXISTS (SELECT 1 FROM billed), COALESCE((SELECT id FROM led), 0),
       COALESCE((SELECT balance_after FROM led), 0), EXISTS (SELECT 1 FROM ps);
