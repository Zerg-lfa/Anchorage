package api

import (
	"os"
	"slices"
	"testing"

	"anchorage/internal/store"
)

func TestMaterializedCatalogScopeAndRefresh(t *testing.T) {
	e, _ := ecoFixture(t)
	s := e.d.Store
	ctx := t.Context()
	if s.Dialect() != store.DriverPostgres {
		t.Skip("PostgreSQL materialized views")
	}
	run := func(name string) {
		t.Helper()
		ddl, err := os.ReadFile("../../scripts/catalog/" + name + ".sql")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.DB.ExecContext(ctx, string(ddl)); err != nil {
			t.Fatal(err)
		}
	}
	projects, err := s.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, p := range projects {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	rev := func() uint64 {
		v, err := s.CatalogRevision(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	check := func(user cred, packages, versions int64) {
		t.Helper()
		var list []ecosystemView
		if code := e.do(user, "GET", "/api/v1/ecosystems", nil, &list); code != 200 {
			t.Fatal(code)
		}
		for _, item := range list {
			if item.Format == store.FormatComposer {
				if item.Packages != packages || item.Versions != versions {
					t.Fatalf("wrong scope for %s: %+v", user.user, item)
				}
				return
			}
		}
		t.Fatal("missing composer")
	}
	before := rev()
	if s.MaterializedCatalog(ctx, ids, before) != nil {
		t.Fatal("unexpected view")
	}
	run("up")
	if got := s.MaterializedCatalog(ctx, ids, before)[store.FormatComposer]; got.Packages != 2 || got.Versions != 5 {
		t.Fatal(got)
	}
	if s.MaterializedCatalog(ctx, ids[1:], before) != nil {
		t.Fatal("partial scope")
	}
	check(admin, 2, 5)
	check(bob, 1, 3)
	check(anon, 0, 0)
	e.addArtifact("privpkg", store.FormatComposer, "private/new", "2.0.0", false)
	if s.MaterializedCatalog(ctx, ids, before) != nil || s.MaterializedCatalog(ctx, ids, rev()) != nil {
		t.Fatal("stale view")
	}
	check(admin, 3, 6)
	check(bob, 1, 3)
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(128115,702)"); err != nil {
		t.Fatal(err)
	}
	if err = s.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if s.MaterializedCatalog(ctx, ids, rev()) != nil {
		t.Fatal("overlapping refresh")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := s.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if got := s.MaterializedCatalog(ctx, ids, rev())[store.FormatComposer]; got.Packages != 3 || got.Versions != 6 {
		t.Fatal(got)
	}
	if err := s.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	run("down")
	if err := s.RefreshCatalog(ctx); err != nil {
		t.Fatal(err)
	}
	if s.MaterializedCatalog(ctx, ids, rev()) != nil {
		t.Fatal("view survived rollback")
	}
	e.addArtifact("shared", store.FormatComposer, "shared/new", "1.0", false)
	check(admin, 4, 7)
	check(bob, 2, 4)
}
