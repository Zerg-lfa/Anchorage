BEGIN;
SET LOCAL lock_timeout = '2s';
SELECT pg_try_advisory_xact_lock(128115, 702) AS acquired \gset
\if :acquired
SELECT NOT EXISTS (
    SELECT FROM anchorage_catalog_totals
    WHERE revision = (SELECT sum(revision)::bigint FROM catalog_revision)
      AND project_ids = ARRAY(SELECT id::bigint FROM projects ORDER BY id)
) AS dirty \gset
\if :dirty
REFRESH MATERIALIZED VIEW CONCURRENTLY anchorage_catalog_totals;
\endif
\endif
COMMIT;
