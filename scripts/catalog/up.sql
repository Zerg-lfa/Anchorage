BEGIN;
SET LOCAL lock_timeout = '2s';
CREATE MATERIALIZED VIEW anchorage_catalog_totals AS
SELECT 1 AS slot,
       (SELECT sum(revision)::bigint FROM catalog_revision) AS revision,
       ARRAY(SELECT id::bigint FROM projects ORDER BY id) AS project_ids,
       coalesce(jsonb_object_agg(format, jsonb_build_object('versions', versions, 'packages', packages)), '{}'::jsonb) AS totals
FROM (
    SELECT format, count(*) AS versions, count(DISTINCT name) AS packages
    FROM artifacts
    GROUP BY format
) AS counts;
CREATE UNIQUE INDEX anchorage_catalog_slot ON anchorage_catalog_totals(slot);
COMMIT;
