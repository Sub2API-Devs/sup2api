-- Structured source of an inspecting plugin's automatic disable
-- (SetInspectedAccountAutoState, CONTRACTS §73.3, §163.3, §164.17):
--   * accounts.auto_disabled_source holds 'usage_limit' (0070), the calling
--     plugin's key from SetInspectedAccountAutoState (such as 'modelcheck'),
--     or '' for failure policies and other writers.
--   * accounts.deferred_auto_disable_source preserves that source while an
--     active usage_limit disable holds the inspecting plugin's disable back,
--     so handing the account over restores it.
--   * The one-off backfill marks existing modelcheck disables (and any held
--     back under an active usage_limit disable) before the column that marks
--     this migration as done exists, so re-running the file leaves later rows
--     untouched.

DO $$
BEGIN
    IF NOT EXISTS (SELECT 1 FROM information_schema.columns
                   WHERE table_schema = current_schema()
                     AND table_name = 'accounts'
                     AND column_name = 'deferred_auto_disable_source') THEN
        ALTER TABLE accounts ADD COLUMN deferred_auto_disable_source varchar(32) NOT NULL DEFAULT '';
        PERFORM set_config('sup2api.auto_disabled_source', 'written', true);
        UPDATE accounts
        SET auto_disabled_source = 'modelcheck'
        WHERE status = 'auto_disabled'
          AND auto_disabled_source = ''
          AND starts_with(status_reason, 'modelcheck: ');
        UPDATE accounts
        SET deferred_auto_disable_source = 'modelcheck'
        WHERE status = 'auto_disabled'
          AND auto_disabled_source = 'usage_limit'
          AND deferred_auto_disable = true
          AND starts_with(deferred_auto_disable_reason, 'modelcheck: ');
    END IF;
END $$;

CREATE OR REPLACE FUNCTION accounts_auto_disabled_source_reset() RETURNS trigger
    LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.status <> 'auto_disabled' THEN
        NEW.auto_disabled_source := '';
    ELSIF TG_OP = 'UPDATE' AND NEW.auto_disabled_source <> ''
        AND coalesce(current_setting('sup2api.auto_disabled_source', true), '') <> 'written'
        AND (OLD.status <> 'auto_disabled' OR NEW.status_reason IS DISTINCT FROM OLD.status_reason
             OR NEW.auto_disabled_until IS DISTINCT FROM OLD.auto_disabled_until) THEN
        NEW.auto_disabled_source := '';
    END IF;
    IF NEW.auto_disabled_source <> 'usage_limit' THEN
        NEW.deferred_auto_disable := false;
        NEW.deferred_auto_disable_reason := '';
        NEW.deferred_auto_disabled_until := NULL;
        NEW.deferred_auto_disable_source := '';
    END IF;
    RETURN NEW;
END;
$$;
