-- A user's own overdraft limit (CONTRACTS §63.7, thread #50): admission lets
-- a request through while the cached balance minus its estimate stays above
-- min_balance minus this limit. NULL takes the billing settings'
-- max_overdraft_per_user. Idempotent.
ALTER TABLE users ADD COLUMN IF NOT EXISTS overdraft_limit numeric(20,8)
    CHECK (overdraft_limit IS NULL OR overdraft_limit >= 0);
