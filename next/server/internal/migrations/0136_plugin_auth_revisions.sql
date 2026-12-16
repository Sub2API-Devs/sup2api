-- Plugin authorization revisions (CONTRACTS §5.7, thread #68): one counter
-- per plugin that every write to what an instance's grant snapshot is read
-- from raises in the same transaction: plugin_permission_grants,
-- plugin_staged_grants and the plugins columns config_enc, egress_policy
-- and resource_limits. The reconcile pass reads it with its plugins
-- statement and reloads an instance's snapshot only when it moved, instead
-- of reading every snapshot every pass. Triggers rather than the writers
-- raise it, so a core that predates this table (a rolling upgrade) raises
-- it too. No foreign key: a plugin's grants are deleted after (cascade) or
-- without its plugins row, and a reinstalled key keeps counting upwards.
-- Only adds objects; an older core ignores them. Idempotent.

SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS plugin_auth_revisions (
    plugin_key text   PRIMARY KEY,
    revision   bigint NOT NULL
);

INSERT INTO plugin_auth_revisions (plugin_key, revision)
SELECT key, 1 FROM plugins
ON CONFLICT (plugin_key) DO NOTHING;

-- plugin_auth_revision_bump raises the revision of each key (a new key
-- starts at 1).
CREATE OR REPLACE FUNCTION plugin_auth_revision_bump(keys text[]) RETURNS void
LANGUAGE sql AS $$
    INSERT INTO plugin_auth_revisions AS r (plugin_key, revision)
    SELECT DISTINCT k, 1 FROM unnest(keys) AS k WHERE k IS NOT NULL
    ON CONFLICT (plugin_key) DO UPDATE SET revision = r.revision + 1
$$;

-- A grant row written: its plugin's revision, both plugins' when an UPDATE
-- moves the row to another plugin.
CREATE OR REPLACE FUNCTION plugin_auth_revision_grant() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    CASE TG_OP
    WHEN 'INSERT' THEN PERFORM plugin_auth_revision_bump(ARRAY[NEW.plugin_key::text]);
    WHEN 'DELETE' THEN PERFORM plugin_auth_revision_bump(ARRAY[OLD.plugin_key::text]);
    ELSE PERFORM plugin_auth_revision_bump(ARRAY[OLD.plugin_key::text, NEW.plugin_key::text]);
    END CASE;
    RETURN NULL;
END;
$$;

-- A grant table truncated: every revision.
CREATE OR REPLACE FUNCTION plugin_auth_revision_all() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    UPDATE plugin_auth_revisions SET revision = revision + 1;
    RETURN NULL;
END;
$$;

-- A plugins row inserted, or its snapshot columns changed.
CREATE OR REPLACE FUNCTION plugin_auth_revision_plugin() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM plugin_auth_revision_bump(ARRAY[NEW.key::text]);
    RETURN NULL;
END;
$$;

DROP TRIGGER IF EXISTS plugin_auth_revision ON plugin_permission_grants;
CREATE TRIGGER plugin_auth_revision AFTER INSERT OR UPDATE OR DELETE ON plugin_permission_grants
FOR EACH ROW EXECUTE FUNCTION plugin_auth_revision_grant();
DROP TRIGGER IF EXISTS plugin_auth_revision_truncate ON plugin_permission_grants;
CREATE TRIGGER plugin_auth_revision_truncate AFTER TRUNCATE ON plugin_permission_grants
FOR EACH STATEMENT EXECUTE FUNCTION plugin_auth_revision_all();

DROP TRIGGER IF EXISTS plugin_auth_revision ON plugin_staged_grants;
CREATE TRIGGER plugin_auth_revision AFTER INSERT OR UPDATE OR DELETE ON plugin_staged_grants
FOR EACH ROW EXECUTE FUNCTION plugin_auth_revision_grant();
DROP TRIGGER IF EXISTS plugin_auth_revision_truncate ON plugin_staged_grants;
CREATE TRIGGER plugin_auth_revision_truncate AFTER TRUNCATE ON plugin_staged_grants
FOR EACH STATEMENT EXECUTE FUNCTION plugin_auth_revision_all();

DROP TRIGGER IF EXISTS plugin_auth_revision_insert ON plugins;
CREATE TRIGGER plugin_auth_revision_insert AFTER INSERT ON plugins
FOR EACH ROW EXECUTE FUNCTION plugin_auth_revision_plugin();
DROP TRIGGER IF EXISTS plugin_auth_revision_update ON plugins;
CREATE TRIGGER plugin_auth_revision_update AFTER UPDATE ON plugins
FOR EACH ROW WHEN (OLD.config_enc IS DISTINCT FROM NEW.config_enc
    OR OLD.egress_policy IS DISTINCT FROM NEW.egress_policy
    OR OLD.resource_limits IS DISTINCT FROM NEW.resource_limits)
EXECUTE FUNCTION plugin_auth_revision_plugin();
