-- A store version has a package per platform (index.json v2 version entry
-- artifacts, CONTRACTS §11.1): plugin_versions.artifacts copies them from the
-- index when a version is installed from the store, platform key
-- ("linux-amd64") -> {url, sha256, size}. package_sha256 / package_url stay
-- the package the installing node took (the reference package: version hash,
-- asset URLs, consent); every other node loads the package of its own
-- platform from artifacts.
--
-- NULL for versions recorded before, uploaded by hand or built in: one
-- package for every node, as before. No backfill. Adds a nullable column
-- only: cores before it ignore it (rolling). Safe to run again.

SET LOCAL lock_timeout = '10s';

ALTER TABLE plugin_versions ADD COLUMN IF NOT EXISTS artifacts jsonb;
