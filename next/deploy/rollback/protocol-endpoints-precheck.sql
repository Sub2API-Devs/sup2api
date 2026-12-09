-- What migration 0132 (openai.images_edit -> openai.images,
-- gemini.stream_generate -> gemini.generate; DESIGN-2026-12-05-PROTOCOL-
-- ENDPOINTS §5) will change, to read before the upgrade to the plugin
-- protocol 4 core (protocol-endpoints-release.md).
--
-- Read-only: one SELECT, on the database of the old core, run in a
-- read-only transaction. After the upgrade only the old_ids lines mean
-- something: all 0.
--
--   PGOPTIONS='-c default_transaction_read_only=on' \
--     psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 --csv \
--     -f protocol-endpoints-precheck.sql > protocol-endpoints-precheck.csv
--
-- It counts usage_logs with a full scan: run it on a replica, or when the
-- table is quiet.
--
-- One line per finding, by section:
--
--   old_ids            subject is a table.column, rows how many rows name an
--                      old id there (one line each, 0 included). The
--                      usage_logs line is what the migration rewrites in
--                      one UPDATE; usage_hourly the rollup rows it merges.
--   one_of_pair        an account (not deleted) whose field (protocols,
--                      extra_protocols, or model_protocols[i] with its
--                      models) lists has but not gains. After the upgrade
--                      the merged protocol is served on the endpoints of
--                      both: the account starts serving gains too. TO
--                      LOOK AT: close the protocol on the account after
--                      the upgrade if gains is not wanted. Also a rule
--                      whose match.protocols lists has but not gains:
--                      subject failure_policy (field retry_rules/<id> or
--                      account_rules/<id>) or sticky_rules (field its
--                      name); it then matches requests on gains too.
--   converter_choice   a converter choice (protocol_converter_choices) of an
--                      old id; subject is "<protocol>/<side>", has its
--                      provider. field: renamed (the provider now takes
--                      the merged protocol), or dropped (the merged
--                      protocol has its own choice, gains its provider,
--                      which stays).
--   one_endpoint_type  an account type (subject) of an installed plugin
--                      whose active manifest declares, on platform field,
--                      the endpoint has but not gains, the other
--                      endpoint of a merged protocol; rows are its accounts
--                      (not deleted). The merged protocol is a declared one
--                      of the type after the upgrade: the migration takes
--                      it out of the extra_protocols of the type's
--                      accounts and adds it to their protocols when those
--                      are listed (not NULL), so such an account appears
--                      under one_of_pair (extra_protocols, has the old id)
--                      and serves both endpoints. The plugin needs a
--                      protocol 4 version anyway.

WITH merged (old, new) AS (
    VALUES ('openai.images_edit', 'openai.images'), ('gemini.stream_generate', 'gemini.generate')
), pair (a, b) AS (
    SELECT old, new FROM merged UNION ALL SELECT new, old FROM merged
), olds AS (
    SELECT array_agg(old) AS ids FROM merged
), named (subject, rows) AS (
    SELECT 'accounts.protocols', count(*) FROM accounts, olds WHERE protocols && ids
    UNION ALL SELECT 'accounts.extra_protocols', count(*) FROM accounts, olds WHERE extra_protocols && ids
    UNION ALL SELECT 'accounts.model_protocols', count(*) FROM accounts
               WHERE model_protocols::text ~ '"(openai\.images_edit|gemini\.stream_generate)"'
    UNION ALL SELECT 'accounts.last_test_protocol', count(*) FROM accounts, olds WHERE last_test_protocol = ANY (ids)
    UNION ALL SELECT 'settings.' || key, count(*) FILTER (WHERE value::text ~ '"(openai\.images_edit|gemini\.stream_generate)"')
                FROM (VALUES ('failure_policy'), ('failure_policy_history')) k(key) LEFT JOIN settings USING (key) GROUP BY key
    UNION ALL SELECT 'sticky_rules.match', count(*) FROM sticky_rules
               WHERE match::text ~ '"(openai\.images_edit|gemini\.stream_generate)"'
    UNION ALL SELECT 'protocol_converter_choices.protocol', count(*) FROM protocol_converter_choices, olds WHERE protocol = ANY (ids)
    UNION ALL SELECT 'plugin_versions.converter_choices', count(*) FROM plugin_versions
               WHERE converter_choices::text ~ '"(openai\.images_edit|gemini\.stream_generate)/'
    UNION ALL SELECT 'async_tasks.protocol', count(*) FROM async_tasks, olds WHERE protocol = ANY (ids)
    UNION ALL SELECT 'task_submission_receipts.protocol', count(*) FROM task_submission_receipts, olds WHERE protocol = ANY (ids)
    UNION ALL SELECT 'usage_hourly.protocol', count(*) FROM usage_hourly, olds WHERE protocol = ANY (ids)
    UNION ALL SELECT 'usage_logs.protocol|upstream_protocol|conversion', count(*) FROM usage_logs, olds
               WHERE protocol = ANY (ids) OR upstream_protocol = ANY (ids)
                  OR (conversion -> 'hops')::text ~ '"(openai\.images_edit|gemini\.stream_generate)"'
), live AS (
    SELECT a.id, a.name, a.status, a.protocols, a.extra_protocols, a.model_protocols
      FROM accounts a WHERE a.deleted_at IS NULL
), lists (id, field, models, protocols) AS (
    SELECT id, 'protocols', NULL::text, protocols FROM live WHERE protocols IS NOT NULL
    UNION ALL SELECT id, 'extra_protocols', NULL, extra_protocols FROM live
    UNION ALL SELECT l.id, 'model_protocols[' || (i - 1) || ']',
                     (SELECT string_agg(m, ' ') FROM jsonb_array_elements_text(e -> 'models') m),
                     ARRAY(SELECT jsonb_array_elements_text(e -> 'protocols'))
                FROM live l,
                     jsonb_array_elements(CASE WHEN jsonb_typeof(l.model_protocols) = 'array' THEN l.model_protocols ELSE '[]' END)
                         WITH ORDINALITY y(e, i)
               WHERE jsonb_typeof(e -> 'protocols') = 'array'
), rules (subject, field, protocols) AS (
    SELECT 'failure_policy', kind || '/' || (r ->> 'id'), ARRAY(SELECT jsonb_array_elements_text(r #> '{match,protocols}'))
      FROM settings s, unnest(ARRAY['retry_rules', 'account_rules']) kind,
           jsonb_array_elements(CASE WHEN jsonb_typeof(s.value -> kind) = 'array' THEN s.value -> kind ELSE '[]' END) r
     WHERE s.key = 'failure_policy' AND jsonb_typeof(r #> '{match,protocols}') = 'array'
    UNION ALL SELECT 'sticky_rules', name, ARRAY(SELECT jsonb_array_elements_text(match -> 'protocols'))
                FROM sticky_rules WHERE jsonb_typeof(match -> 'protocols') = 'array'
), declared AS (
    SELECT p.key || '/' || (t ->> 'id') AS type, p.key AS plugin_key, t ->> 'id' AS type_id,
           ap ->> 'platform' AS platform, ap -> 'endpoints' AS endpoints
      FROM plugins p
      JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = coalesce(p.active_version, p.desired_version),
           jsonb_array_elements(CASE WHEN jsonb_typeof(v.manifest -> 'accountTypes') = 'array' THEN v.manifest -> 'accountTypes' ELSE '[]' END) t,
           jsonb_array_elements(CASE WHEN jsonb_typeof(t -> 'platforms') = 'array' THEN t -> 'platforms' ELSE '[]' END) ap
     WHERE jsonb_typeof(ap -> 'endpoints') = 'array'
), endpoint_pair (platform, a, b) AS (
    VALUES ('openai', 'images_generations', 'images_edits'),
           ('gemini', 'generate_content', 'stream_generate_content'),
           ('gemini', 'generate_content_v1', 'stream_generate_content_v1')
)
SELECT 'old_ids' AS section, subject, NULL::bigint AS account_id, NULL AS account_name, NULL AS account_state,
       NULL AS field, NULL AS models, NULL AS has, NULL AS gains, rows
  FROM named
UNION ALL
SELECT 'one_of_pair', NULL, l.id, a.name, a.status, l.field, l.models, pair.a, pair.b, NULL
  FROM lists l JOIN live a ON a.id = l.id, pair
 WHERE pair.a = ANY (l.protocols) AND NOT pair.b = ANY (l.protocols)
UNION ALL
SELECT 'one_of_pair', r.subject, NULL, NULL, NULL, r.field, NULL, pair.a, pair.b, NULL
  FROM rules r, pair
 WHERE pair.a = ANY (r.protocols) AND NOT pair.b = ANY (r.protocols)
UNION ALL
SELECT 'converter_choice', o.protocol || '/' || o.side, NULL, NULL, NULL,
       CASE WHEN n.protocol IS NULL THEN 'renamed' ELSE 'dropped' END, NULL, o.provider_plugin_key, n.provider_plugin_key, NULL
  FROM protocol_converter_choices o
  JOIN merged m ON m.old = o.protocol
  LEFT JOIN protocol_converter_choices n ON n.protocol = m.new AND n.side = o.side
UNION ALL
SELECT 'one_endpoint_type', d.type, NULL, NULL, NULL, d.platform, NULL, x.has, x.gains,
       (SELECT count(*) FROM accounts c WHERE c.plugin_key = d.plugin_key AND c.type = d.type_id AND c.deleted_at IS NULL)
  FROM declared d
  JOIN endpoint_pair e ON e.platform = d.platform,
       LATERAL (VALUES (e.a, e.b), (e.b, e.a)) x(has, gains)
 WHERE jsonb_exists(d.endpoints, x.has) AND NOT jsonb_exists(d.endpoints, x.gains)
 ORDER BY 1, 2, 3, 6, 8;
