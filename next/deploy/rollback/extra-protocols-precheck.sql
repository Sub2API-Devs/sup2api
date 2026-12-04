-- What migration 0130 (adapted protocols -> accounts.extra_protocols, design
-- #25 §E.3, CONTRACTS §110) will do to the accounts there are, to read
-- before the upgrade to the protocol 3 core (extra-protocols-release.md).
--
-- Read-only: one SELECT. It reads accounts.protocols and
-- accounts.model_protocols (migration 0106) and the manifests of the
-- installed plugins, no column of the upgrade, so it runs on the database
-- of the old core. After the upgrade it prints nothing of use: the accounts
-- are moved already.
--
--   psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 --csv \
--     -f extra-protocols-precheck.sql > extra-protocols-precheck.csv
--
-- The adapted protocols of each account type are the constants of the
-- migration (0130_adapted_to_extra_protocols.sql): change both together.
--
-- One line per finding, by section:
--
--   moved          an account of a type that adapted protocols. Nothing to
--                  do: after the upgrade it serves what it serves now.
--                  extra_protocols_after is what the migration ticks on it,
--                  protocols_after what is left of protocols. In both
--                  protocols columns "all" is NULL (every declared
--                  protocol) and an empty value is none of them.
--   emptied_entry  a model_protocols entry of such an account that lists
--                  only adapted protocols the account has closed in
--                  protocols. Its models are served on no protocol today
--                  and stay so; the migration keeps the entry, with an
--                  empty protocol list. The API refuses an empty list
--                  (required), so the account cannot be saved again until
--                  the entry is fixed. TO DO, before the upgrade or right
--                  after it: give the entry the protocols its models are
--                  to be served on, or delete the entry (its models are
--                  then served like every model no entry lists).
--   unknown_type   an account type of another plugin whose manifest still
--                  declares adapted (protocol 2). The migration does not
--                  know what it adapted: after the upgrade its accounts
--                  (accounts = how many, deleted ones left out) stop
--                  serving those endpoints (adapted lists them) until an
--                  administrator ticks the protocols on each account, or
--                  the plugin author says what to move.
--
--   account_state  deleted, or the account's status now.
--   models         the models of the entry (emptied_entry).

WITH adapted (plugin_key, type, protocols) AS (
    VALUES ('codex',        'codex_device',     ARRAY['openai.chat', 'openai.images', 'openai.images_edit']),
           ('codex',        'codex_oauth',      ARRAY['openai.chat', 'openai.images', 'openai.images_edit']),
           ('azure_openai', 'azure_deployment', ARRAY['openai.responses'])
), moved AS (
    SELECT a.id, a.name, a.plugin_key, a.type, a.protocols, a.model_protocols, d.protocols AS adapted,
           CASE WHEN a.deleted_at IS NOT NULL THEN 'deleted' ELSE a.status END AS state
      FROM accounts a
      JOIN adapted d ON d.plugin_key = a.plugin_key AND d.type = a.type
), entries AS (
    SELECT m.*, i, e,
           ARRAY(SELECT p FROM jsonb_array_elements_text(e -> 'protocols') p
                  WHERE p <> ALL (m.adapted) OR p = ANY (m.protocols)) AS kept
      FROM moved m,
           jsonb_array_elements(CASE WHEN jsonb_typeof(m.model_protocols) = 'array' THEN m.model_protocols ELSE '[]' END)
               WITH ORDINALITY y(e, i)
     WHERE m.protocols IS NOT NULL
       AND jsonb_typeof(e -> 'protocols') = 'array'
), unknown AS (
    SELECT p.key AS plugin_key, t ->> 'id' AS type,
           ARRAY(SELECT DISTINCT k FROM jsonb_array_elements(t -> 'platforms') ap,
                        jsonb_object_keys(CASE WHEN jsonb_typeof(ap -> 'adapted') = 'object' THEN ap -> 'adapted' ELSE '{}' END) k
                  ORDER BY k) AS endpoints
      FROM plugins p
      JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = coalesce(p.active_version, p.desired_version),
           jsonb_array_elements(CASE WHEN jsonb_typeof(v.manifest -> 'accountTypes') = 'array' THEN v.manifest -> 'accountTypes' ELSE '[]' END) t
     WHERE jsonb_typeof(t -> 'platforms') = 'array'
       AND NOT EXISTS (SELECT 1 FROM adapted d WHERE d.plugin_key = p.key AND d.type = t ->> 'id')
)
SELECT section, account_id, account_name, account_type, account_state,
       CASE WHEN account_id IS NOT NULL THEN coalesce(array_to_string(protocols_now, ' '), 'all') END  AS protocols_now,
       array_to_string(extra_protocols_after, ' ')                                                      AS extra_protocols_after,
       CASE WHEN section = 'moved' THEN coalesce(array_to_string(protocols_after, ' '), 'all') END      AS protocols_after,
       models, accounts, adapted
  FROM (
    SELECT 1 AS ord, 'moved' AS section, m.id AS account_id, m.name::text AS account_name,
           m.plugin_key || '/' || m.type AS account_type, m.state AS account_state,
           m.protocols AS protocols_now,
           ARRAY(SELECT p FROM unnest(m.adapted) WITH ORDINALITY u(p, n)
                  WHERE m.protocols IS NULL OR p = ANY (m.protocols) ORDER BY n) AS extra_protocols_after,
           CASE WHEN m.protocols IS NOT NULL THEN ARRAY(SELECT p FROM unnest(m.protocols) WITH ORDINALITY u(p, n)
                  WHERE p <> ALL (m.adapted) ORDER BY n) END AS protocols_after,
           NULL::text AS models, NULL::bigint AS accounts, NULL::text AS adapted, 0::bigint AS i
      FROM moved m
    UNION ALL
    SELECT 2, 'emptied_entry', e.id, e.name::text, e.plugin_key || '/' || e.type, e.state,
           e.protocols, NULL, NULL,
           (SELECT string_agg(x, ' ') FROM jsonb_array_elements_text(e.e -> 'models') x), NULL, NULL, e.i
      FROM entries e
     WHERE e.kept = '{}' AND jsonb_array_length(e.e -> 'protocols') > 0
    UNION ALL
    SELECT 3, 'unknown_type', NULL, NULL, u.plugin_key || '/' || u.type, NULL, NULL, NULL, NULL, NULL,
           (SELECT count(*) FROM accounts a WHERE a.plugin_key = u.plugin_key AND a.type = u.type AND a.deleted_at IS NULL),
           array_to_string(u.endpoints, ' '), 0
      FROM unknown u
     WHERE u.endpoints <> '{}'
  ) r
 ORDER BY ord, account_type, account_id, i;
