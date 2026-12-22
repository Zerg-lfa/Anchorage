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

func (s *Store) CatalogNames(ctx context.Context, format string, ids []int64) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	scope, params := idsIn(s.dialect, "project_id", ids)
	return s.distinctCatalogNames(ctx, "format=? AND "+scope, append([]any{format}, params...))
}

func (s *Store) distinctCatalogNames(ctx context.Context, where string, args []any) ([]string, error) {
	rows, err := s.projectReader().QueryContext(ctx, "SELECT DISTINCT name FROM artifacts WHERE "+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	return names, rows.Err()
}

func (s *Store) VisitCatalogNames(ctx context.Context, format string, ids []int64, names []string, visit func(Artifact)) error {
	if len(ids) == 0 || len(names) == 0 {
		return nil
	}
	scope, params := idsIn(s.dialect, "project_id", ids)
	args := append([]any{format}, params...)
	for _, name := range names {
		args = append(args, name)
	}
	rows, err := s.projectReader().QueryContext(ctx, "SELECT id,project_id,name,version,size,created_at,updated_at FROM artifacts WHERE format=? AND "+scope+" AND name IN ("+scanPlaceholders(len(names))+")", args...)
	if err != nil {
		return err
	}
	return visitPackageRows(rows, format, visit)
}

type ComposerFilter struct {
	Query                            string
	Updated, OnlyVulnerable, ByUsage bool
	Offset, Limit                    int
}

type ComposerNames struct {
	Names             []string
	Total, Vulnerable int
}

func (s *Store) ComposerPageNames(ctx context.Context, ids, findings []int64, f ComposerFilter) (ComposerNames, error) {
	var page ComposerNames
	if len(ids) == 0 || f.OnlyVulnerable && len(findings) == 0 {
		return page, nil
	}
	scope, params := "project_id = ANY(?::bigint[])", []any{ids}
	if s.dialect != dialectPostgres {
		scope, params = idsIn(s.dialect, "project_id", ids)
	}
	args := append([]any{FormatComposer}, params...)
	where := "format=? AND " + scope
	if f.Query != "" {
		where += ` AND name LIKE ? ESCAPE '\'`
		args = append(args, "%"+LikeEscape(f.Query)+"%")
	}
	if len(findings) > 0 {
		condition, values := idsIn(s.dialect, "id", findings)
		if f.OnlyVulnerable {
			where += " AND name IN (SELECT name FROM artifacts WHERE " + condition + ")"
			args = append(args, values...)
		} else if f.Query != "" {
			if err := s.projectReader().QueryRowContext(ctx, "SELECT COUNT(*) FROM artifacts WHERE "+where+" AND "+condition, append(args, values...)...).Scan(&page.Vulnerable); err != nil {
				return page, err
			}
		} else {
			page.Vulnerable = len(findings)
		}
	}
	if f.ByUsage {
		names, err := s.distinctCatalogNames(ctx, where, args)
		page.Names = names
		page.Total = len(names)
		if f.OnlyVulnerable {
			page.Vulnerable = page.Total
		}
		return page, err
	}
	order := s.dialect.pick("name", `name COLLATE "C"`)
	if f.Updated {
		order = "MAX(updated_at) DESC, " + order
	}
	q := "SELECT name, COUNT(*) OVER () FROM artifacts WHERE " + where + " GROUP BY name ORDER BY " + order + " LIMIT ? OFFSET ?"
	rows, err := s.projectReader().QueryContext(ctx, q, append(args, f.Limit, f.Offset)...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name, &page.Total); err != nil {
			return page, err
		}
		page.Names = append(page.Names, name)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if f.Offset > 0 && len(page.Names) == 0 {
		if err := s.projectReader().QueryRowContext(ctx, "SELECT COUNT(DISTINCT name) FROM artifacts WHERE "+where, args...).Scan(&page.Total); err != nil {
			return page, err
		}
	}
	if f.OnlyVulnerable {
		page.Vulnerable = page.Total
	}
	return page, nil
}
