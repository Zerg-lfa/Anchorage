package store

import (
	"context"
	"database/sql"
	"maps"
	"time"
)

func (s *Store) projectReader() *sql.DB {
	if s.versionReaders != nil {
		return s.versionReaders
	}
	return s.DB
}

func (s *Store) ProjectUsageAndCounts(ctx context.Context) (map[int64]int64, map[int64]*ArtifactCounts, error) {
	usage, counts, err := s.artifactTotals(ctx)
	if err != nil {
		return nil, nil, err
	}
	if err := s.addDockerUsage(ctx, usage); err != nil {
		return nil, nil, err
	}
	return usage, counts, nil
}

type ArtifactTotals struct {
	revision uint64
	expires  time.Time
	usage    map[int64]int64
	counts   map[int64]*ArtifactCounts
}

func (s *Store) RefreshProjectTotals(ctx context.Context, previous *ArtifactTotals) (map[int64]int64, map[int64]*ArtifactCounts, *ArtifactTotals, error) {
	if s.dialect != dialectPostgres {
		usage, counts, err := s.ProjectUsageAndCounts(ctx)
		return usage, counts, nil, err
	}
	before, readErr := s.CatalogRevision(ctx)
	if previous == nil || readErr != nil || previous.revision != before || !time.Now().Before(previous.expires) {
		usage, counts, err := s.artifactTotals(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		previous = &ArtifactTotals{revision: before, usage: usage, counts: counts}
		if after, err := s.CatalogRevision(ctx); readErr == nil && err == nil && before == after {
			previous.expires = time.Now().Add(time.Minute)
		}
	}
	usage := maps.Clone(previous.usage)
	if err := s.addDockerUsage(ctx, usage); err != nil {
		return nil, nil, nil, err
	}
	return usage, previous.counts, previous, nil
}

func (s *Store) artifactTotals(ctx context.Context) (map[int64]int64, map[int64]*ArtifactCounts, error) {
	usage := map[int64]int64{}
	counts := map[int64]*ArtifactCounts{}
	top, _ := dockerTopLevelSQL(s.dialect, 0, "")
	rows, err := s.projectReader().QueryContext(ctx, `
		SELECT project_id, format, COUNT(*), COALESCE(SUM(size), 0), 0
		FROM artifacts WHERE format <> 'docker' GROUP BY project_id, format
		UNION ALL
		SELECT project_id, format, COUNT(*), 0, COUNT(DISTINCT name)
		FROM artifacts WHERE format = 'docker' AND `+top+` GROUP BY project_id, format`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var pid, n, size, names int64
		var format string
		if err := rows.Scan(&pid, &format, &n, &size, &names); err != nil {
			return nil, nil, err
		}
		c := counts[pid]
		if c == nil {
			c = ZeroArtifactCounts()
			counts[pid] = c
		}
		c.ByFormat[format] = n
		if format == FormatDocker {
			c.Images = n
			c.Repositories = names
		} else {
			c.Packages += n
			usage[pid] += size
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	return usage, counts, nil
}

func (s *Store) addDockerUsage(ctx context.Context, usage map[int64]int64) error {
	add := func(id, n int64) { usage[id] += n }
	// Docker blobs, manifest bodies and non-foreign layers, deduplicated by
	// digest within each project.
	blobQ := `WITH refs(project_id, digest, size) AS (
		  SELECT project_id, digest, size FROM docker_blob_links
		  UNION ALL
		  SELECT project_id, digest, CAST(COALESCE(json_extract(metadata,'$.manifest_size'), 0) AS INTEGER)
		    FROM artifacts WHERE format=?1
		  UNION ALL
		  SELECT project_id, digest, COALESCE((SELECT MAX(b.size) FROM docker_blob_links b WHERE b.digest=layers.digest), layers.size)
		    FROM (
		      SELECT a.project_id, json_extract(l.value,'$.digest') AS digest,
		             MAX(CAST(COALESCE(json_extract(l.value,'$.size'), 0) AS INTEGER)) AS size
		        FROM artifacts a, jsonb_each(a.metadata,'$.layers') l
		       WHERE a.format=?1 AND json_type(l.value,'$.urls') IS NULL
		       GROUP BY a.project_id, json_extract(l.value,'$.digest')
		    ) layers
		)
		SELECT project_id, COALESCE(SUM(sz), 0) FROM (SELECT project_id, MAX(size) AS sz FROM refs WHERE digest IS NOT NULL GROUP BY project_id, digest) GROUP BY project_id`
	if s.dialect == dialectPostgres {
		blobQ = `WITH refs(project_id, digest, size) AS (
		  SELECT project_id, digest, size FROM docker_blob_links
		  UNION ALL
		  SELECT project_id, digest, COALESCE(CAST(metadata::jsonb ->> 'manifest_size' AS BIGINT), 0)
		    FROM artifacts WHERE format=?1
		  UNION ALL
		  SELECT a.project_id, l ->> 'digest',
		         COALESCE((SELECT MAX(b.size) FROM docker_blob_links b WHERE b.digest = l ->> 'digest'),
		                  CAST(l ->> 'size' AS BIGINT), 0)
		    FROM artifacts a, anchorage_json_array(a.metadata, 'layers') l
		    WHERE a.format=?1 AND l -> 'urls' IS NULL
		)
		SELECT project_id, CAST(COALESCE(SUM(sz), 0) AS BIGINT) FROM (SELECT project_id, MAX(size) AS sz FROM refs WHERE digest IS NOT NULL GROUP BY project_id, digest) m GROUP BY project_id`
	}
	if err := s.sumByProject(ctx, blobQ, []any{FormatDocker}, add); err != nil {
		return err
	}

	// Recent docker uploads still counting toward the quota.
	since := time.Now().Add(-UploadStaleAfter).Unix()
	if err := s.sumByProject(ctx, `SELECT project_id, COALESCE(SUM(size), 0) FROM docker_uploads WHERE updated_unix>=? GROUP BY project_id`,
		[]any{since}, add); err != nil {
		return err
	}
	return nil
}

// sumByProject runs query (it must select project_id and a single integer in
// that order) and calls add for every row.
func (s *Store) sumByProject(ctx context.Context, query string, args []any, add func(id, n int64)) error {
	rows, err := s.projectReader().QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, n int64
		if err := rows.Scan(&id, &n); err != nil {
			return err
		}
		add(id, n)
	}
	return rows.Err()
}

// ZeroArtifactCounts is an all-zero ArtifactCounts with every format present.
func ZeroArtifactCounts() *ArtifactCounts {
	return &ArtifactCounts{ByFormat: map[string]int64{FormatDocker: 0, FormatPyPI: 0, FormatComposer: 0, FormatGo: 0, FormatNpm: 0}}
}
