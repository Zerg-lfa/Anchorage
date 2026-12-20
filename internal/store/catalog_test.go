package store

import "testing"

func TestCatalogRevisionAcrossReplicas(t *testing.T) {
	open := testDBOpener(t)
	writer, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx := t.Context()
	rev := func() uint64 {
		t.Helper()
		value, err := reader.CatalogRevision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	prior := rev()
	changed := func() {
		t.Helper()
		if next := rev(); next <= prior {
			t.Fatalf("revision did not advance from %d", prior)
		} else {
			prior = next
		}
	}
	p := &Project{Name: "catalog"}
	if err := writer.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	a := &Artifact{ProjectID: p.ID, Format: FormatPyPI, Name: "test", Version: "1.0"}
	if err := writer.UpsertArtifact(ctx, a); err != nil {
		t.Fatal(err)
	}
	changed()
	if _, err := writer.DB.ExecContext(ctx, "DELETE FROM scan_reports WHERE artifact_id=?", a.ID); err != nil {
		t.Fatal(err)
	}
	if rev() != prior {
		t.Fatal("empty write invalidated read model")
	}
	tx, err := writer.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "UPDATE artifacts SET size=1 WHERE id=?", a.ID); err != nil {
		t.Fatal(err)
	}
	if rev() != prior {
		t.Fatal("saw uncommitted revision")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if rev() != prior {
		t.Fatal("rollback invalidated read model")
	}
	report := &ScanReport{ArtifactID: a.ID, Scanner: "osv", Status: ScanSuccess, Summary: map[string]int{"HIGH": 1}}
	if err := writer.CreateScanReport(ctx, report); err != nil {
		t.Fatal(err)
	}
	changed()
	if _, err := writer.DB.ExecContext(ctx, "UPDATE scan_reports SET summary='{}' WHERE id=?", report.ID); err != nil {
		t.Fatal(err)
	}
	changed()
	if err := writer.DeleteArtifact(ctx, a.ID); err != nil {
		t.Fatal(err)
	}
	changed()
}
