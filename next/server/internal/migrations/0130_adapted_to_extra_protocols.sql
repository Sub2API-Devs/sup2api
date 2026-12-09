-- Moves the protocols an account type used to adapt into the account's
-- extra_protocols (design #25 §E.3, CONTRACTS §110), so that every account
-- serves after the upgrade exactly the (model, protocol) pairs it served
-- before. Runs together with the protocol 3 core only: a core before it
-- reads protocols and model_protocols the old way (deploy/rollback/
-- extra-protocols-release.md, with the rollback).
--
-- Before, a protocol a type adapted counted as one of its own: an account
-- served it unless protocols (an array) left it out, and a model a
-- model_protocols entry lists needed it in both the entry and protocols.
-- Now it is a protocol the type does not declare: an account serves it
-- when extra_protocols lists it, and for a model an entry lists the entry
-- alone decides. So, for the accounts of the types below:
--
--   protocols IS NULL    extra_protocols := every protocol the type adapted;
--                        nothing else changes.
--   protocols an array   extra_protocols := the adapted protocols it lists,
--                        which leave protocols; the adapted protocols it
--                        does not list leave every model_protocols entry,
--                        which would open them again otherwise. An entry
--                        left without a protocol stays, empty: its models
--                        were served on nothing and still are; dropped,
--                        they would be served as models no entry lists.
--
-- The types and what they adapted are constants: a migration cannot read
-- the plugins. An account type of another plugin that used adapted is not
-- known here; extra-protocols-precheck.sql lists those before the upgrade.
--
-- accounts_protocols_backup_0130 keeps protocols and model_protocols of
-- every account of these types as they were, for the rollback script. It
-- is also what makes a rerun safe: only accounts without a backup row are
-- moved, so an account moved already is never judged again by its new
-- protocols.

SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS accounts_protocols_backup_0130 (
    id              bigint      PRIMARY KEY,
    protocols       text[],
    model_protocols jsonb       NOT NULL,
    backed_up_at    timestamptz NOT NULL DEFAULT now()
);

WITH adapted (plugin_key, type, protocols) AS (
    VALUES ('codex',        'codex_device',     ARRAY['openai.chat', 'openai.images', 'openai.images_edit']),
           ('codex',        'codex_oauth',      ARRAY['openai.chat', 'openai.images', 'openai.images_edit']),
           ('azure_openai', 'azure_deployment', ARRAY['openai.responses'])
), todo AS (
    INSERT INTO accounts_protocols_backup_0130 (id, protocols, model_protocols)
    SELECT a.id, a.protocols, a.model_protocols
      FROM accounts a
      JOIN adapted d ON d.plugin_key = a.plugin_key AND d.type = a.type
    ON CONFLICT (id) DO NOTHING
    RETURNING id, protocols, model_protocols
)
UPDATE accounts a
   SET extra_protocols = ARRAY(
           SELECT p FROM unnest(d.protocols) WITH ORDINALITY u(p, n)
            WHERE t.protocols IS NULL OR p = ANY (t.protocols)
            ORDER BY n),
       protocols = CASE WHEN t.protocols IS NOT NULL THEN ARRAY(
           SELECT p FROM unnest(t.protocols) WITH ORDINALITY u(p, n)
            WHERE p <> ALL (d.protocols)
            ORDER BY n) END,
       model_protocols = CASE WHEN t.protocols IS NULL OR jsonb_typeof(t.model_protocols) IS DISTINCT FROM 'array' THEN t.model_protocols ELSE (
           SELECT coalesce(jsonb_agg(
                      CASE WHEN jsonb_typeof(e -> 'protocols') IS DISTINCT FROM 'array' THEN e ELSE jsonb_set(e, '{protocols}', (
                          SELECT coalesce(jsonb_agg(p ORDER BY n), '[]'::jsonb)
                            FROM jsonb_array_elements_text(e -> 'protocols') WITH ORDINALITY x(p, n)
                           WHERE p <> ALL (d.protocols) OR p = ANY (t.protocols))) END
                      ORDER BY i), '[]'::jsonb)
             FROM jsonb_array_elements(t.model_protocols) WITH ORDINALITY y(e, i)) END
  FROM todo t, adapted d
 WHERE a.id = t.id AND d.plugin_key = a.plugin_key AND d.type = a.type;
