package store

import (
	"context"
	"encoding/json"
)

type CatalogTotals struct {
	Versions int64
	Packages int64
}

func (s *Store) MaterializedCatalog(ctx context.Context, sortedIDs []int64, revision uint64) map[string]CatalogTotals {
	if s.dialect != dialectPostgres || len(sortedIDs) == 0 {
		return nil
	}
	var installed bool
	if err := s.DB.QueryRowContext(ctx, "SELECT to_regclass('anchorage_catalog_totals') IS NOT NULL").Scan(&installed); err != nil || !installed {
		return nil
	}
	var data []byte
	err := s.DB.QueryRowContext(ctx, `SELECT totals FROM anchorage_catalog_totals
 WHERE slot=1 AND revision=? AND revision=(SELECT sum(revision)::bigint FROM catalog_revision)
 AND project_ids=?::bigint[] AND project_ids=ARRAY(SELECT id::bigint FROM projects ORDER BY id)`, revision, sortedIDs).Scan(&data)
	if err != nil {
		return nil
	}
	var totals map[string]CatalogTotals
	if json.Unmarshal(data, &totals) != nil {
		return nil
	}
	return totals
}

func (s *Store) RefreshCatalog(ctx context.Context) error {
	if s.dialect != dialectPostgres {
		return nil
	}
	_, err := s.DB.ExecContext(ctx, `DO $refresh$
 BEGIN
  IF to_regclass('anchorage_catalog_totals') IS NULL THEN RETURN; END IF;
  IF NOT pg_try_advisory_xact_lock(128115,702) THEN RETURN; END IF;
  SET LOCAL lock_timeout = '2s';
  IF NOT EXISTS (
   SELECT FROM anchorage_catalog_totals
   WHERE revision=(SELECT sum(revision)::bigint FROM catalog_revision)
   AND project_ids=ARRAY(SELECT id::bigint FROM projects ORDER BY id)
  ) THEN
   REFRESH MATERIALIZED VIEW CONCURRENTLY anchorage_catalog_totals;
  END IF;
 END
 $refresh$`)
	return err
}
