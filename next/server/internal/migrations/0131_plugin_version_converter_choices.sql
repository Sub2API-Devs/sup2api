-- The converter choices an administrator made while approving a plugin
-- version (design #25 §H.4): POST .../consent, an install with consent, and
-- POST /plugins/:key/enable or /upgrade carry converter_choices
-- ("<protocol>/inbound" -> keep | replace) and confirm_builtin. The core
-- keeps them on the version and writes protocol_converter_choices from them
-- once the version is the plugin's active one and the plugin is enabled:
-- a version that never runs replaces nothing.
--
-- converter_choices is NULL when nothing waits: before any consent, and
-- again after the choices were applied. confirm_builtin and
-- converter_choices_by (the administrator, 0 for the system) are read with
-- it only.
--
-- 0130 is the data migration of accounts.extra_protocols (design #25
-- §E.3), a file of its own.
--
-- Adds nullable or defaulted columns only: cores before it ignore them.
-- Safe to run again.

SET LOCAL lock_timeout = '10s';

ALTER TABLE plugin_versions ADD COLUMN IF NOT EXISTS converter_choices jsonb;
ALTER TABLE plugin_versions ADD COLUMN IF NOT EXISTS confirm_builtin boolean NOT NULL DEFAULT false;
ALTER TABLE plugin_versions ADD COLUMN IF NOT EXISTS converter_choices_by bigint NOT NULL DEFAULT 0;
