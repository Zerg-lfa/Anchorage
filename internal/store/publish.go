package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// PublishArtifact writes a and inserts its new files in ONE transaction, so
// readers never see an artifact row whose files are not written yet (or a
// half-published version after a failure). files get ArtifactID/ID/CreatedAt
// set.
//
//   - a.ID == 0: a new version is inserted; if the version already exists
//     the result is ErrConflict.
//   - a.ID != 0: the existing artifact a.ID is extended (its row updated);
//     if it was deleted meanwhile the result is ErrNotFound and nothing is
//     written, so a concurrent delete never resurrects the version with the
//     old digest / metadata (R9-3).
//
// A duplicate filename yields ErrConflict and nothing is written. a.Size is
// derived from the files inside the transaction.
func (s *Store) PublishArtifact(ctx context.Context, a *Artifact, files []*ArtifactFile) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	t := now()
	if len(a.Metadata) == 0 {
		a.Metadata = json.RawMessage(`{}`)
	}
	newTarball := a.ID == 0 && a.Format == FormatNpm && len(files) == 1
	if newTarball && s.dialect == dialectPostgres {
		return s.publishNpmTarball(ctx, tx, a, files[0], t)
	}
	if newTarball {
		a.Size = files[0].Size
	}
	if a.ID == 0 {
		err = tx.QueryRowContext(ctx, `INSERT INTO artifacts(project_id,format,name,version,digest,size,media_type,metadata,pushed_by,created_at,updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)
			RETURNING id, created_at, updated_at`,
			a.ProjectID, a.Format, a.Name, a.Version, a.Digest, a.Size, a.MediaType, string(a.Metadata), a.PushedBy, t, t).Scan(&a.ID, &a.CreatedAt, &a.UpdatedAt)
		if isUnique(err) {
			a.ID = 0
			return ErrConflict
		}
	} else {
		err = tx.QueryRowContext(ctx, `UPDATE artifacts SET digest=?, media_type=?, metadata=?, pushed_by=?, updated_at=?
			WHERE id=? AND project_id=? AND format=? AND name=? AND version=?
			RETURNING created_at, updated_at`,
			a.Digest, a.MediaType, string(a.Metadata), a.PushedBy, t,
			a.ID, a.ProjectID, a.Format, a.Name, a.Version).Scan(&a.CreatedAt, &a.UpdatedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
	}
	if err != nil {
		return err
	}
	for _, f := range files {
		f.ArtifactID, f.CreatedAt = a.ID, t
		err := tx.QueryRowContext(ctx, `INSERT INTO artifact_files(artifact_id,filename,blob_key,sha256,size,created_at) VALUES(?,?,?,?,?,?) RETURNING id`,
			f.ArtifactID, f.Filename, f.BlobKey, f.SHA256, f.Size, f.CreatedAt).Scan(&f.ID)
		if isUnique(err) {
			return ErrConflict
		}
		if err != nil {
			return err
		}
	}
	if !newTarball {
		// The size is what the file rows hold now, not what the caller read
		// before the transaction (R9-3).
		if err := tx.QueryRowContext(ctx, `UPDATE artifacts SET size=(SELECT COALESCE(SUM(size),0) FROM artifact_files WHERE artifact_id=?) WHERE id=? RETURNING size`,
			a.ID, a.ID).Scan(&a.Size); err != nil {
			return err
		}
	}
	err = tx.Commit()
	if err == nil {
		s.packageRevision.Add(1)
	}
	return err
}

func (s *Store) publishNpmTarball(ctx context.Context, tx *sql.Tx, a *Artifact, f *ArtifactFile, t time.Time) error {
	var artifactID, fileID int64
	err := tx.QueryRowContext(ctx, `WITH inserted AS (
		INSERT INTO artifacts(project_id,format,name,version,digest,size,media_type,metadata,pushed_by,created_at,updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)
		RETURNING id, size, created_at
	)
	INSERT INTO artifact_files(artifact_id,filename,blob_key,sha256,size,created_at)
	SELECT id,?,?,?,size,created_at FROM inserted
	RETURNING artifact_id,id`, a.ProjectID, a.Format, a.Name, a.Version, a.Digest, f.Size, a.MediaType, string(a.Metadata), a.PushedBy, t, t, f.Filename, f.BlobKey, f.SHA256).Scan(&artifactID, &fileID)
	if isUnique(err) {
		return ErrConflict
	}
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.ID, a.Size, a.CreatedAt, a.UpdatedAt = artifactID, f.Size, t, t
	f.ArtifactID, f.ID, f.CreatedAt = artifactID, fileID, t
	s.packageRevision.Add(1)
	return nil
}
