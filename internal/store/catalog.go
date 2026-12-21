package store

import "context"

func init() {
	const state = `CREATE TABLE catalog_revision (slot INTEGER PRIMARY KEY, revision BIGINT NOT NULL);`
	sqlite := state + `INSERT INTO catalog_revision VALUES(0,0);`
	pg := state + `
INSERT INTO catalog_revision SELECT slot,0 FROM generate_series(0,63) AS slot;
CREATE FUNCTION bump_catalog_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP <> 'TRUNCATE' THEN
  IF NOT EXISTS (SELECT FROM changed_rows) THEN RETURN NULL; END IF;
 END IF;
 UPDATE catalog_revision SET revision=revision+1 WHERE slot=pg_backend_pid()%64;
 RETURN NULL;
END;
$$;
`
	for _, table := range []string{"artifacts", "scan_reports"} {
		for _, op := range []string{"insert", "update", "delete"} {
			trigger := "CREATE TRIGGER catalog_" + table + "_" + op + " AFTER " + op + " ON " + table
			sqlite += trigger + " BEGIN UPDATE catalog_revision SET revision=revision+1 WHERE slot=0; END;\n"
			source := "NEW"
			if op == "delete" {
				source = "OLD"
			}
			pg += trigger + " REFERENCING " + source + " TABLE AS changed_rows FOR EACH STATEMENT EXECUTE FUNCTION bump_catalog_revision();\n"
		}
		pg += "CREATE TRIGGER catalog_" + table + "_truncate AFTER TRUNCATE ON " + table + " FOR EACH STATEMENT EXECUTE FUNCTION bump_catalog_revision();\n"
	}
	RegisterMigration(701, "catalog_revision", sqlite)
	PostgresMigration(701, pg)
}

func (s *Store) CatalogRevision(ctx context.Context) (uint64, error) {
	var v uint64
	err := s.DB.QueryRowContext(ctx, "SELECT CAST(SUM(revision) AS BIGINT) FROM catalog_revision").Scan(&v)
	return v, err
}

func (s *Store) VisitCatalogPage(ctx context.Context, format string, ids []int64, limit, offset int, visit func(Artifact)) error {
	if len(ids) == 0 {
		return nil
	}
	scope, params := "project_id = ANY(?::bigint[])", []any{ids}
	if s.dialect != dialectPostgres {
		scope, params = idsIn(s.dialect, "project_id", ids)
	}
	where := "format=? AND " + scope
	args := append([]any{format}, params...)
	args = append(args, args...)
	args = append(args, limit, offset)
	rows, err := s.projectReader().QueryContext(ctx, `SELECT id,project_id,name,version,size,created_at,updated_at FROM artifacts WHERE `+where+
		` AND name IN (SELECT DISTINCT name FROM artifacts WHERE `+where+` ORDER BY name LIMIT ? OFFSET ?)`, args...)
	if err != nil {
		return err
	}
	return visitPackageRows(rows, format, visit)
}
