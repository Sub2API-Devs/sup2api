-- Reconciliation after a load test (design §6.3 step 4.3). Every line must
-- read ok = t. Works for the pgbench fixture (users 900001..) and, with
-- -v lo=<id> -v hi=<id>, for the users of an end-to-end run.
--   psql "$PGURL" -f verify.sql
\if :{?lo}
\else
  \set lo 900001
  \set hi 999999
\endif

-- 1. No usage row is left pending (run 2 minutes after the load stops).
SELECT 'no pending rows' AS check, count(*) AS n, count(*) = 0 AS ok
FROM usage_logs WHERE user_id BETWEEN :lo AND :hi AND billing_status IN ('pending', 'failed');

-- 2. Every billed row with a cost has exactly one usage: ledger entry, and no entry is orphaned.
SELECT 'one ledger entry per billed row' AS check,
       count(*) FILTER (WHERE l.id IS NULL) AS missing,
       (SELECT count(*) FROM balance_ledger x WHERE x.user_id BETWEEN :lo AND :hi AND x.kind = 'usage'
          AND NOT EXISTS (SELECT 1 FROM usage_logs y WHERE 'usage:' || y.request_id = x.idempotency_key)) AS orphaned,
       count(*) FILTER (WHERE l.id IS NULL) = 0 AS ok
FROM usage_logs u
LEFT JOIN balance_ledger l ON l.idempotency_key = 'usage:' || u.request_id
WHERE u.user_id BETWEEN :lo AND :hi AND u.billing_status = 'billed' AND u.total_cost > 0;

-- 3. Σ billed total_cost == −Σ usage ledger delta, per user.
SELECT 'cost equals ledger' AS check, u.user_id, sum(u.total_cost) AS billed,
       (SELECT -sum(delta) FROM balance_ledger l WHERE l.user_id = u.user_id AND l.kind = 'usage') AS ledger,
       sum(u.total_cost) = (SELECT -sum(delta) FROM balance_ledger l WHERE l.user_id = u.user_id AND l.kind = 'usage') AS ok
FROM usage_logs u
WHERE u.user_id BETWEEN :lo AND :hi AND u.billing_status = 'billed'
GROUP BY u.user_id ORDER BY u.user_id;

-- 4. The balance_after chain is continuous in ledger id order and ends at the balance.
SELECT 'ledger chain' AS check, c.user_id, count(*) FILTER (WHERE NOT c.linked) AS breaks,
       bool_and(c.linked) AND max(c.balance_after) FILTER (WHERE c.last) = b.balance AS ok
FROM (
  SELECT user_id, balance_after,
         coalesce(lag(balance_after) OVER w + delta = balance_after, true) AS linked,
         row_number() OVER (PARTITION BY user_id ORDER BY id DESC) = 1 AS last
  FROM balance_ledger WHERE user_id BETWEEN :lo AND :hi
  WINDOW w AS (PARTITION BY user_id ORDER BY id)
) c JOIN user_balances b USING (user_id)
GROUP BY c.user_id, b.balance ORDER BY c.user_id;
