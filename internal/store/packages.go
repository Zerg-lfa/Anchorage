package store

import (
	"context"
	"database/sql"
	"time"
)

// Helpers for the package formats (pypi, composer, go). No tables of their
// own: packages use the core artifacts / artifact_files tables.

// Migration 103 (core range, R11-10): artifacts looked up by format and name
// across projects (ecosystems API, usage joins); artifacts_lookup starts
// with project_id and does not serve them.
func init() {
	RegisterMigration(103, "artifacts_format_name", `
CREATE INDEX artifacts_format_name ON artifacts(format, name, project_id);
`)
}

// ListPackageNames returns the distinct artifact names of a format in a project, sorted.
func (s *Store) ListPackageNames(ctx context.Context, projectID int64, format string) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT name FROM artifacts WHERE project_id=? AND format=? ORDER BY name`, projectID, format)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// ListFormatArtifacts returns all artifacts of format in the given projects
// (none when projectIDs is empty), optionally filtered by a name substring
// (query) or an exact name. Metadata is not loaded.
func (s *Store) ListFormatArtifacts(ctx context.Context, format string, projectIDs []int64, query, name string) ([]*Artifact, error) {
	var out []*Artifact
	for len(projectIDs) > 0 {
		chunk := projectIDs
		if len(chunk) > 500 {
			chunk = chunk[:500]
		}
		projectIDs = projectIDs[len(chunk):]
		q := `SELECT id, project_id, format, name, version, digest, size, media_type, '{}', pushed_by, created_at, updated_at
			FROM artifacts WHERE format=? AND project_id IN (` + scanPlaceholders(len(chunk)) + `)`
		args := []any{format}
		for _, id := range chunk {
			args = append(args, id)
		}
		if query != "" {
			q += ` AND name LIKE ? ESCAPE '\'`
			args = append(args, "%"+LikeEscape(query)+"%")
		}
		if name != "" {
			q += ` AND name=?`
			args = append(args, name)
		}
		rows, err := s.DB.QueryContext(ctx, q, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			a, err := scanArtifact(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out = append(out, a)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func (s *Store) VisitPackageVersions(ctx context.Context, format string, projectIDs []int64, query string, visit func(Artifact)) error {
	for len(projectIDs) > 0 {
		n := min(len(projectIDs), 500)
		q := `SELECT id,project_id,name,version,size,created_at,updated_at FROM artifacts WHERE format=? AND project_id IN (` + scanPlaceholders(n) + `)`
		args := make([]any, n+1)
		args[0] = format
		for i, id := range projectIDs[:n] {
			args[i+1] = id
		}
		projectIDs = projectIDs[n:]
		if query != "" {
			q += ` AND name LIKE ? ESCAPE '\'`
			args = append(args, "%"+LikeEscape(query)+"%")
		}
		rows, err := s.DB.QueryContext(ctx, q, args...)
		if err != nil {
			return err
		}
		if err := visitPackageRows(rows, format, visit); err != nil {
			return err
		}
	}
	return nil
}

func visitPackageRows(rows *sql.Rows, format string, visit func(Artifact)) error {
	defer rows.Close()
	v := Artifact{Format: format}
	for rows.Next() {
		if err := rows.Scan(&v.ID, &v.ProjectID, &v.Name, &v.Version, &v.Size, &v.CreatedAt, &v.UpdatedAt); err != nil {
			return err
		}
		visit(v)
	}
	return rows.Err()
}

type PackageVersion struct {
	ID        int64
	Name      string
	Version   string
	CreatedAt time.Time
}

func (s *Store) OverviewScanCandidates(ctx context.Context, projects []int64) ([]int64, error) {
	ids := []int64{}
	if len(projects) == 0 {
		return ids, nil
	}
	visible, args := idsIn(s.dialect, "a.project_id", projects)
	rows, err := s.projectReader().QueryContext(ctx, `SELECT MIN(a.id)
		FROM scan_reports r JOIN artifacts a ON a.id=r.artifact_id
		WHERE r.status=? AND r.summary <> '{}' AND a.format NOT IN (?,?) AND `+visible+`
		GROUP BY a.format, a.name`, append([]any{ScanSuccess, FormatDocker, FormatNpm}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func (s *Store) CountFormatVersions(ctx context.Context, format string, projectIDs []int64) (versions, packages int64, err error) {
	if len(projectIDs) == 0 {
		return 0, 0, nil
	}
	visible, args := idsIn(s.dialect, "project_id", projectIDs)
	err = s.projectReader().QueryRowContext(ctx, `SELECT COUNT(*), COUNT(DISTINCT name) FROM artifacts WHERE format=? AND `+visible, append([]any{format}, args...)...).Scan(&versions, &packages)
	return
}

func (s *Store) ListFormatVersions(ctx context.Context, format string, projectIDs []int64) ([][]PackageVersion, error) {
	var blocks [][]PackageVersion
	err := s.VisitFormatVersions(ctx, format, projectIDs, nil, func(v PackageVersion) {
		if len(blocks) == 0 || len(blocks[len(blocks)-1]) == cap(blocks[len(blocks)-1]) {
			blocks = append(blocks, make([]PackageVersion, 0, 512))
		}
		last := len(blocks) - 1
		blocks[last] = append(blocks[last], v)
	})
	if err != nil {
		return nil, err
	}
	return blocks, nil
}

func (s *Store) VisitFormatVersions(ctx context.Context, format string, projectIDs, scanned []int64, visit func(PackageVersion)) error {
	if len(projectIDs) == 0 || (scanned != nil && len(scanned) == 0) {
		return nil
	}
	projectColumn := "project_id"
	if scanned != nil && len(projectIDs) > 1 && s.Dialect() == DriverSQLite {
		projectColumn = "CAST(project_id AS INTEGER)"
	}
	visible, params := idsIn(s.dialect, projectColumn, projectIDs)
	query := `SELECT id, name, version, created_at FROM artifacts WHERE format=? AND ` + visible
	args := append([]any{format}, params...)
	if scanned != nil {
		match, ids := idsIn(s.dialect, "id", scanned)
		query += ` AND name IN (SELECT name FROM artifacts WHERE format=? AND ` + match + `)`
		args = append(args, format)
		args = append(args, ids...)
	}
	rows, err := s.projectReader().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var v PackageVersion
	for rows.Next() {
		if err := rows.Scan(&v.ID, &v.Name, &v.Version, &v.CreatedAt); err != nil {
			return err
		}
		visit(v)
	}
	return rows.Err()
}

// LatestSuccessfulScanReports returns the newest successful report of each
// artifact (artifacts without one are absent).
func (s *Store) LatestSuccessfulScanReports(ctx context.Context, artifactIDs []int64) (map[int64]*ScanReport, error) {
	out := map[int64]*ScanReport{}
	for len(artifactIDs) > 0 {
		chunk := artifactIDs
		if len(chunk) > 500 {
			chunk = chunk[:500]
		}
		artifactIDs = artifactIDs[len(chunk):]
		args := []any{ScanSuccess}
		for _, id := range chunk {
			args = append(args, id)
		}
		rows, err := s.DB.QueryContext(ctx, `SELECT `+scanReportCols+` FROM scan_reports WHERE id IN (
			SELECT MAX(id) FROM scan_reports WHERE status=? AND artifact_id IN (`+scanPlaceholders(len(chunk))+`) GROUP BY artifact_id)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r, err := scanScanReport(rows)
			if err != nil {
				rows.Close()
				return nil, err
			}
			out[r.ArtifactID] = r
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
