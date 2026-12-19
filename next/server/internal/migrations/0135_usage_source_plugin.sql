-- The source of a usage record (CONTRACTS §163): the key of the plugin that
-- made the request outside the gateway, '' for a gateway request. An account
-- probe (HostService.ProbeAccountModel) is written with the calling plugin
-- here, no user, key or group (0), billing_status 'free' and total_cost 0:
-- the balance, the key quota, the account usage cost and the statistics'
-- cost never count it; billing_detail.reference_cost keeps what its price
-- would have charged.
--
-- ADD COLUMN with a constant default only changes the catalog: no table
-- rewrite. Fail fast when the lock is not to be had (0108's reason).
SET LOCAL lock_timeout = '10s';

ALTER TABLE usage_logs ADD COLUMN IF NOT EXISTS source_plugin varchar(64) NOT NULL DEFAULT '';
