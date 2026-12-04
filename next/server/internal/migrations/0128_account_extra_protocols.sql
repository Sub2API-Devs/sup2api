-- The extra protocols of an account (CONTRACTS §110, protocol 3): the
-- inbound protocols its type does not declare that the administrator opens
-- on it, served through a conversion for every model no model_protocols
-- entry covers. Empty for every account there is: the protocols an account
-- type used to adapt are moved here by a later migration, together with the
-- core that reads the column.
--
-- Adds a column with a constant default only: cores before it ignore it
-- (rolling). Safe to run again.

SET LOCAL lock_timeout = '10s';

ALTER TABLE accounts ADD COLUMN IF NOT EXISTS extra_protocols text[] NOT NULL DEFAULT '{}';
