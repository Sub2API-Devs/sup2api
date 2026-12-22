-- A credential renewal rewrites credentials_enc for the same account, so a
-- change of credentials_enc, settings or proxy_id no longer empties the quota
-- snapshot (0053 did): it starts a new generation, which voids the query in
-- flight and the observations of older requests, and keeps the windows last
-- seen. Only another plugin_key or type empties it here; an administrator
-- saving other credentials empties it in the same transaction
-- (store.ResetAccountQuota).
CREATE OR REPLACE FUNCTION invalidate_account_quota_identity() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF (NEW.plugin_key,NEW.type) IS DISTINCT FROM (OLD.plugin_key,OLD.type) THEN
        UPDATE account_quota_snapshots SET windows='{}',source='',error='',updated_at=NULL,last_passive_at=NULL,
            generation=nextval('account_quota_generation_seq'),revision=revision+1,lease_until=NULL,
            next_check_at=CASE WHEN auto_refresh THEN now() END,refresh_status='pending',failures=0
        WHERE account_id=NEW.id;
    ELSIF (NEW.credentials_enc,NEW.settings,NEW.proxy_id) IS DISTINCT FROM (OLD.credentials_enc,OLD.settings,OLD.proxy_id) THEN
        UPDATE account_quota_snapshots SET error='',
            generation=nextval('account_quota_generation_seq'),revision=revision+1,lease_until=NULL,
            next_check_at=CASE WHEN auto_refresh THEN now() END,
            refresh_status=CASE WHEN updated_at IS NULL THEN 'pending' ELSE 'ready' END,failures=0
        WHERE account_id=NEW.id;
    ELSIF (NEW.status,NEW.schedulable,NEW.deleted_at) IS DISTINCT FROM (OLD.status,OLD.schedulable,OLD.deleted_at) THEN
        UPDATE account_quota_snapshots SET generation=nextval('account_quota_generation_seq'),lease_until=NULL
        WHERE account_id=NEW.id;
    END IF;
    RETURN NEW;
END;
$$;
