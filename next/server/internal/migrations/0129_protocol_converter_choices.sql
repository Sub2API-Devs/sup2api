-- Who provides the inbound side of a protocol when it is not the protocol's
-- owner (design #25 §D.3, §E.2): one row per (protocol, side) an
-- administrator handed to another plugin's converter. No row: the owner's
-- converter is the one in effect. Every node reads the table when it binds
-- the converters of a plugin generation, so the provider in effect is the
-- same on every node whatever the order plugins were installed or loaded
-- in. Only the inbound side can be replaced; the outbound side is always
-- the owner's.
--
-- owner is the protocol's owner when the choice was made ('core' or a
-- plugin key; '' when no running plugin declared the protocol), kept for
-- the record of what a revert goes back to.
--
-- notifications.kind names what a notification of the core is about
-- (converter_inactive, converter_reverted, converter_unhealthy); '' for
-- every other notification.
--
-- Adds a table and a column with a default only: cores before it ignore
-- both. Safe to run again.

SET LOCAL lock_timeout = '10s';

CREATE TABLE IF NOT EXISTS protocol_converter_choices (
    protocol            text        NOT NULL,
    side                text        NOT NULL,
    provider_plugin_key text        NOT NULL,
    owner               text        NOT NULL,
    chosen_by           bigint      NOT NULL,
    chosen_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (protocol, side),
    CONSTRAINT protocol_converter_choices_side_chk CHECK (side = 'inbound')
);

ALTER TABLE notifications ADD COLUMN IF NOT EXISTS kind varchar(40) NOT NULL DEFAULT '';
