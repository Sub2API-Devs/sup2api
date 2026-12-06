-- One protocol, several endpoints (DESIGN-2026-12-05-PROTOCOL-ENDPOINTS §5,
-- plugin protocol 4): openai.images_edit is merged into openai.images and
-- gemini.stream_generate into gemini.generate. Every stored protocol id is
-- renamed; a list holding both ids keeps the protocol once, where the first
-- of them stood. No alias is left: the owner agreed to rewrite the history.
--
--   accounts             protocols, extra_protocols (text[]), the protocols
--                        of each model_protocols entry, last_test_protocol;
--                        extra_protocols then hands a merged protocol the
--                        account's type declares now (one endpoint of a pair
--                        before, by the manifest of its enabled version) to
--                        protocols, unless that is NULL (all of them)
--   settings             failure_policy and failure_policy_history: the
--                        match.protocols of every retry and account rule
--   sticky_rules         match.protocols
--   protocol_converter_choices
--                        (protocol, side) is the key: an old row whose new
--                        key has a row already is dropped (the new id's
--                        choice stays), the others are renamed
--   plugin_versions      converter_choices keys "<protocol>/inbound", the
--                        same way
--   async_tasks, task_submission_receipts
--                        protocol
--   usage_logs           protocol, upstream_protocol, conversion.hops (a
--                        path: renamed, repeats kept), also where an old
--                        id is only a hop
--   usage_hourly         protocol; rows that meet on one key are summed
--
-- Left as they are: audit_logs, notifications and the events outbox (what
-- was said at the time), the manifests of stored plugin versions (packages
-- as published), accounts_protocols_backup_0130 (only the 0130 rollback
-- script reads it, and no rollback crosses this migration), and the tables
-- of plugins (their own migrations).
--
-- One way: the protocol 3 core and plugins do not know the merged ids
-- apart (deploy/rollback/protocol-endpoints-release.md). Safe to run
-- again: only rows naming an old id, or an extra protocol their type
-- declares, are written, and writing them twice changes nothing.

SET LOCAL lock_timeout = '10s';

-- The protocol an id names now.
CREATE FUNCTION protocol_endpoints_id(p text) RETURNS text LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE p WHEN 'openai.images_edit' THEN 'openai.images'
                  WHEN 'gemini.stream_generate' THEN 'gemini.generate'
                  ELSE p END
$$;

-- Whether a JSON value names an old id, as a string or as the protocol of a
-- converter choice key.
CREATE FUNCTION protocol_endpoints_named(j jsonb) RETURNS boolean LANGUAGE sql IMMUTABLE AS $$
    SELECT j::text ~ '"(openai\.images_edit|gemini\.stream_generate)[/"]'
$$;

-- A JSON string renamed; other values stay as they are.
CREATE FUNCTION protocol_endpoints_value(x jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(x) = 'string' THEN to_jsonb(protocol_endpoints_id(x #>> '{}')) ELSE x END
$$;

-- A list of protocols renamed, each protocol once at its first place; NULL
-- stays NULL.
CREATE FUNCTION protocol_endpoints_list(a text[]) RETURNS text[] LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN a IS NOT NULL THEN ARRAY(
        SELECT protocol_endpoints_id(p) FROM unnest(a) WITH ORDINALITY u(p, n)
         GROUP BY 1 ORDER BY min(n)) END
$$;

-- protocol_endpoints_list for a JSON array; other values stay as they are.
CREATE FUNCTION protocol_endpoints_json(j jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(j) = 'array' THEN (
        SELECT coalesce(jsonb_agg(e ORDER BY n), '[]') FROM (
            SELECT protocol_endpoints_value(x) AS e, min(i) AS n
              FROM jsonb_array_elements(j) WITH ORDINALITY y(x, i)
             GROUP BY 1) s)
    ELSE j END
$$;

-- An object with the list at path renamed, when there is one.
CREATE FUNCTION protocol_endpoints_at(o jsonb, path text[]) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(o #> path) = 'array' THEN jsonb_set(o, path, protocol_endpoints_json(o #> path)) ELSE o END
$$;

-- Each object of an array with the list at path renamed.
CREATE FUNCTION protocol_endpoints_each(a jsonb, path text[]) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(a) = 'array' THEN (
        SELECT coalesce(jsonb_agg(protocol_endpoints_at(e, path) ORDER BY i), '[]')
          FROM jsonb_array_elements(a) WITH ORDINALITY y(e, i))
    ELSE a END
$$;

-- A conversion with each hop renamed: hops is a path, a protocol may stand
-- in it twice.
CREATE FUNCTION protocol_endpoints_hops(c jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(c -> 'hops') = 'array' THEN jsonb_set(c, '{hops}', (
        SELECT coalesce(jsonb_agg(protocol_endpoints_value(x) ORDER BY i), '[]')
          FROM jsonb_array_elements(c -> 'hops') WITH ORDINALITY y(x, i)))
    ELSE c END
$$;

-- A failure policy with the match of every rule renamed.
CREATE FUNCTION protocol_endpoints_policy(p jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(p) = 'object' THEN p
        || CASE WHEN p -> 'retry_rules' IS NOT NULL THEN jsonb_build_object('retry_rules', protocol_endpoints_each(p -> 'retry_rules', '{match,protocols}')) ELSE '{}' END
        || CASE WHEN p -> 'account_rules' IS NOT NULL THEN jsonb_build_object('account_rules', protocol_endpoints_each(p -> 'account_rules', '{match,protocols}')) ELSE '{}' END
    ELSE p END
$$;

-- Converter choices keyed "<protocol>/<side>" renamed; where an old key and
-- its new key both answer, the new key's answer stays.
CREATE FUNCTION protocol_endpoints_choices(c jsonb) RETURNS jsonb LANGUAGE sql IMMUTABLE AS $$
    SELECT CASE WHEN jsonb_typeof(c) = 'object' THEN (
        SELECT coalesce(jsonb_object_agg(k, v), '{}') FROM (
            SELECT DISTINCT ON (k) k, v FROM (
                SELECT protocol_endpoints_id(split_part(key, '/', 1)) || substr(key, length(split_part(key, '/', 1)) + 1) AS k,
                       value AS v, key AS was
                  FROM jsonb_each(c)) e
             ORDER BY k, was = k DESC) s)
    ELSE c END
$$;

-- ---------------------------------------------------------------- configuration

UPDATE accounts
   SET protocols          = protocol_endpoints_list(protocols),
       extra_protocols    = protocol_endpoints_list(extra_protocols),
       model_protocols    = protocol_endpoints_each(model_protocols, '{protocols}'),
       last_test_protocol = protocol_endpoints_id(last_test_protocol)
 WHERE protocols && '{openai.images_edit,gemini.stream_generate}'
    OR extra_protocols && '{openai.images_edit,gemini.stream_generate}'
    OR protocol_endpoints_named(model_protocols)
    OR last_test_protocol IN ('openai.images_edit', 'gemini.stream_generate');

-- A type declaring one endpoint of a pair could list the other protocol in
-- extra_protocols, a conversion then. Merged, it is the type's own
-- protocol, which extra_protocols does not hold: it leaves, by the
-- endpoints the manifest of the plugin's enabled version lists
-- (protocol-endpoints-precheck.sql, one_endpoint_type), for the end of
-- protocols when the account lists them: opening one endpoint opens both.
WITH endpoint (platform, id, protocol) AS (
    VALUES ('openai', 'images_generations', 'openai.images'), ('openai', 'images_edits', 'openai.images'),
           ('gemini', 'generate_content', 'gemini.generate'), ('gemini', 'stream_generate_content', 'gemini.generate'),
           ('gemini', 'generate_content_v1', 'gemini.generate'), ('gemini', 'stream_generate_content_v1', 'gemini.generate')
), declared AS (
    SELECT p.key AS plugin_key, t ->> 'id' AS type, array_agg(DISTINCT e.protocol) AS protocols
      FROM plugins p
      JOIN plugin_versions v ON v.plugin_key = p.key AND v.version = coalesce(p.active_version, p.desired_version)
     CROSS JOIN jsonb_array_elements(CASE WHEN jsonb_typeof(v.manifest -> 'accountTypes') = 'array' THEN v.manifest -> 'accountTypes' ELSE '[]' END) t
     CROSS JOIN jsonb_array_elements(CASE WHEN jsonb_typeof(t -> 'platforms') = 'array' THEN t -> 'platforms' ELSE '[]' END) ap
      JOIN endpoint e ON e.platform = ap ->> 'platform' AND jsonb_typeof(ap -> 'endpoints') = 'array' AND jsonb_exists(ap -> 'endpoints', e.id)
     GROUP BY 1, 2
)
UPDATE accounts a
   SET extra_protocols = ARRAY(SELECT p FROM unnest(a.extra_protocols) WITH ORDINALITY u(p, n) WHERE p <> ALL (d.protocols) ORDER BY n),
       protocols       = CASE WHEN a.protocols IS NOT NULL THEN protocol_endpoints_list(a.protocols ||
           ARRAY(SELECT p FROM unnest(a.extra_protocols) WITH ORDINALITY u(p, n) WHERE p = ANY (d.protocols) ORDER BY n)) END
  FROM declared d
 WHERE a.plugin_key = d.plugin_key AND a.type = d.type AND a.extra_protocols && d.protocols;

UPDATE settings SET value = protocol_endpoints_policy(value)
 WHERE key = 'failure_policy' AND protocol_endpoints_named(value);
UPDATE settings
   SET value = jsonb_set(value, '{policies}', (
           SELECT coalesce(jsonb_agg(protocol_endpoints_policy(p) ORDER BY i), '[]')
             FROM jsonb_array_elements(value -> 'policies') WITH ORDINALITY y(p, i)))
 WHERE key = 'failure_policy_history' AND jsonb_typeof(value -> 'policies') = 'array' AND protocol_endpoints_named(value);

UPDATE sticky_rules SET match = protocol_endpoints_at(match, '{protocols}')
 WHERE protocol_endpoints_named(match);

DELETE FROM protocol_converter_choices o
 USING protocol_converter_choices n
 WHERE o.protocol IN ('openai.images_edit', 'gemini.stream_generate')
   AND n.protocol = protocol_endpoints_id(o.protocol) AND n.side = o.side;
UPDATE protocol_converter_choices SET protocol = protocol_endpoints_id(protocol)
 WHERE protocol IN ('openai.images_edit', 'gemini.stream_generate');

UPDATE plugin_versions SET converter_choices = protocol_endpoints_choices(converter_choices)
 WHERE protocol_endpoints_named(converter_choices);

UPDATE async_tasks SET protocol = protocol_endpoints_id(protocol)
 WHERE protocol IN ('openai.images_edit', 'gemini.stream_generate');
UPDATE task_submission_receipts SET protocol = protocol_endpoints_id(protocol)
 WHERE protocol IN ('openai.images_edit', 'gemini.stream_generate');

-- ---------------------------------------------------------------- usage

-- The rollup is merged below, so the rewrite of usage_logs does not mark its
-- hours for a recount (usage_hourly_mark_update, 0092): one mark per row of
-- history would make the statistics read those hours live until the rollup
-- caught up. The trigger is re-enabled below in the same transaction; other
-- sessions never see it off.
ALTER TABLE usage_logs DISABLE TRIGGER usage_hourly_mark_update;

UPDATE usage_logs
   SET protocol          = protocol_endpoints_id(protocol),
       upstream_protocol = protocol_endpoints_id(upstream_protocol),
       conversion        = protocol_endpoints_hops(conversion)
 WHERE protocol IN ('openai.images_edit', 'gemini.stream_generate')
    OR upstream_protocol IN ('openai.images_edit', 'gemini.stream_generate')
    OR protocol_endpoints_named(conversion -> 'hops');

ALTER TABLE usage_logs ENABLE TRIGGER usage_hourly_mark_update;

-- Every rollup row whose key, renamed, is the key of a row of an old id is
-- taken out and put back summed under the new id. usage_hourly has no key
-- constraint: its key is the hour and the dimensions (usage/rollup.go
-- rollupDims), account_id being nullable.
WITH merged AS (
    SELECT DISTINCT created_at, user_id, api_key_id, group_id, account_id, model, upstream_model,
           protocol_endpoints_id(protocol) AS protocol, platform
      FROM usage_hourly
     WHERE protocol IN ('openai.images_edit', 'gemini.stream_generate')
), gone AS (
    DELETE FROM usage_hourly h
     USING merged m
     WHERE protocol_endpoints_id(h.protocol) = m.protocol
       AND (h.created_at, h.user_id, h.api_key_id, h.group_id, h.model, h.upstream_model, h.platform)
         = (m.created_at, m.user_id, m.api_key_id, m.group_id, m.model, m.upstream_model, m.platform)
       AND h.account_id IS NOT DISTINCT FROM m.account_id
    RETURNING h.*
)
INSERT INTO usage_hourly (created_at, user_id, api_key_id, group_id, account_id, model, upstream_model, protocol, platform,
       requests, success, input_tokens, output_tokens, cache_read_tokens, cache_write_tokens, total_cost, standard_cost,
       prompt_rows, prompt_tokens, anomalous_rows, estimated_rows, estimated_cost,
       latency_sum, latency_rows, first_token_sum, first_token_rows)
SELECT created_at, user_id, api_key_id, group_id, account_id, model, upstream_model, protocol_endpoints_id(protocol), platform,
       sum(requests), sum(success), sum(input_tokens), sum(output_tokens), sum(cache_read_tokens), sum(cache_write_tokens),
       sum(total_cost), sum(standard_cost), sum(prompt_rows), sum(prompt_tokens), sum(anomalous_rows), sum(estimated_rows),
       sum(estimated_cost), sum(latency_sum), sum(latency_rows), sum(first_token_sum), sum(first_token_rows)
  FROM gone
 GROUP BY created_at, user_id, api_key_id, group_id, account_id, model, upstream_model, protocol_endpoints_id(protocol), platform;

DROP FUNCTION protocol_endpoints_choices(jsonb);
DROP FUNCTION protocol_endpoints_policy(jsonb);
DROP FUNCTION protocol_endpoints_hops(jsonb);
DROP FUNCTION protocol_endpoints_each(jsonb, text[]);
DROP FUNCTION protocol_endpoints_at(jsonb, text[]);
DROP FUNCTION protocol_endpoints_json(jsonb);
DROP FUNCTION protocol_endpoints_list(text[]);
DROP FUNCTION protocol_endpoints_value(jsonb);
DROP FUNCTION protocol_endpoints_named(jsonb);
DROP FUNCTION protocol_endpoints_id(text);
