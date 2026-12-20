BEGIN;
SET LOCAL lock_timeout = '2s';
DROP MATERIALIZED VIEW IF EXISTS anchorage_catalog_totals;
COMMIT;
