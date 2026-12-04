-- Undoes migration 0130 (adapted protocols -> accounts.extra_protocols,
-- design #25 §E.4) for a rollback to the core before protocol 3. Run it
-- after the new core is stopped and before the old one starts
-- (extra-protocols-release.md):
--
--   psql "$DATABASE_URL" -X -q -v ON_ERROR_STOP=1 -f extra-protocols-rollback.sql
--
-- It brings the accounts back to what they were when 0130 ran, no more:
--
--   - protocols and model_protocols of every account 0130 looked at are
--     restored from accounts_protocols_backup_0130, whatever was saved on
--     them since;
--   - extra_protocols is emptied on every account: nothing was ticked
--     before the upgrade, and the old core does not read the column;
--   - the backup table and the record of 0130 go, so the next upgrade runs
--     0130 again on the restored accounts.
--
-- Not kept: what administrators changed after the upgrade on these fields.
-- Not touched: accounts created after the upgrade (the old core reads
-- their protocols the old way: check them by hand), the column
-- extra_protocols and the tables of 0129 and 0131, which the old core
-- ignores.
--
-- One transaction. It fails, changing nothing, on a database 0130 never
-- ran on (no backup table): there is nothing to undo then.

BEGIN;

SET LOCAL lock_timeout = '10s';

UPDATE accounts a
   SET protocols = b.protocols, model_protocols = b.model_protocols
  FROM accounts_protocols_backup_0130 b
 WHERE a.id = b.id;

UPDATE accounts SET extra_protocols = '{}' WHERE extra_protocols <> '{}';

DROP TABLE accounts_protocols_backup_0130;

DELETE FROM schema_migrations WHERE id = '0130_adapted_to_extra_protocols.sql';

COMMIT;
