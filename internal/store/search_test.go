package store

import (
	"reflect"
	"testing"
)

func TestSearchArtifactsProjectScope(t *testing.T) {
	s := opsStore(t)
	ctx := t.Context()
	var ids []int64
	for _, name := range []string{"z", "a", "hidden"} {
		p := &Project{Name: name}
		if err := s.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, p.ID)
		a := &Artifact{ProjectID: p.ID, Name: "common", Format: FormatPyPI, Version: "1"}
		if err := s.UpsertArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE artifacts SET updated_at=(SELECT MIN(created_at) FROM artifacts)"); err != nil {
		t.Fatal(err)
	}
	f := ArtifactFilter{Limit: 100, TopLevel: true, Query: "common"}
	for _, scope := range [][]int64{nil, {}, ids[:1], ids[:2]} {
		got, err := s.SearchArtifacts(ctx, scope, f)
		indexed, indexErr := s.SearchVisibleArtifacts(ctx, scope, f, true)
		if indexErr != nil || !reflect.DeepEqual(got, indexed) {
			t.Fatalf("indexed scope %v: %v %v", scope, indexed, indexErr)
		}
		if err != nil || len(got) != len(scope) {
			t.Fatalf("scope %v: %v %v", scope, got, err)
		}
		for i, a := range got {
			if a.ProjectID != scope[len(scope)-1-i] {
				t.Fatalf("scope %v: unexpected project %d", scope, a.ProjectID)
			}
		}
	}
}
