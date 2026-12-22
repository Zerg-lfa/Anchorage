package store

import "context"

func init() {
	RegisterMigration(104, "artifacts_search_name", `CREATE INDEX IF NOT EXISTS artifacts_search_name ON artifacts(name);`)
	PostgresMigration(104, `CREATE INDEX IF NOT EXISTS artifacts_search_name ON artifacts(name COLLATE "C");`)
}

func (s *Store) SearchArtifacts(ctx context.Context, ids []int64, f ArtifactFilter) ([]*Artifact, error) {
	return s.SearchVisibleArtifacts(ctx, ids, f, false)
}

func (s *Store) SearchVisibleArtifacts(ctx context.Context, ids []int64, f ArtifactFilter, global bool) ([]*Artifact, error) {
	if len(ids) == 0 || f.Limit <= 0 {
		return nil, nil
	}
	topLevel := f.TopLevel
	f.TopLevel = false
	w, args := s.artifactWhere(f)
	scope, params := "project_id = ANY(?::bigint[])", []any{ids}
	if s.dialect != dialectPostgres {
		scope, params = idsIn(s.dialect, "project_id", ids)
	}
	w += " AND " + scope
	args = append(args, params...)
	if topLevel {
		w += " AND " + dockerTopLevelScopedSQL(s.dialect, " AND p."+scope)
		args = append(args, params...)
	}
	order := s.dialect.pick("name", `name COLLATE "C"`)
	source := "artifacts"
	if global && s.dialect != dialectPostgres && f.Format == "" && len(f.Formats) == 0 {
		source += " INDEXED BY artifacts_search_name"
	}
	q := `SELECT ` + artifactCols + ` FROM ` + source + w + ` ORDER BY ` + order + `, updated_at DESC,
     (SELECT name FROM projects WHERE id=artifacts.project_id), created_at DESC, id DESC LIMIT ?`
	return s.queryArtifacts(ctx, q, append(args, f.Limit)...)
}
