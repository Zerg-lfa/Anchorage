package api

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"anchorage/internal/store"
)

func TestPackageListSummary(t *testing.T) {
	e, _ := ecoFixture(t)
	for _, v := range []string{"1.0rc1", "1.0", "2.0rc1", "1.1", "1.2rc1"} {
		e.addArtifact("pubpkg", store.FormatPyPI, "different", v, false)
	}
	for _, c := range []cred{alice, bob, anon} {
		for _, path := range []string{
			"php/packages?sort=usage&page_size=1",
			"php/packages?sort=usage&page_size=1&page=2",
			"php/packages?sort=usage&page=99",
			"php/packages?sort=updated",
			"php/packages?sort=updated&page_size=1&page=2",
			"php/packages?sort=updated&q=log",
			"php/packages?q=acme",
			"php/packages?q=%25",
			"php/packages?q=acme&page=90",
			"python/packages?sort=name",
			"php/packages?sort=usage&q=log",
			"php/packages?sort=usage&q=acme&page_size=1",
			"php/packages?sort=usage&q=acme&page_size=1&page=2",
			"php/packages?sort=usage&q=acme&page=90",
			"php/packages?sort=usage&q=%25",
			"php/packages?sort=usage&vulnerable=1",
			"php/packages?sort=usage&vulnerable=1&q=log",
			"php/packages?vulnerable=1",
			"php/packages?vulnerable=1&q=log",
			"php/packages?vulnerable=1&sort=updated",
			"python/packages?page_size=1&page=2",
		} {
			get := func(extra string) map[string]any {
				var page map[string]any
				if code := e.do(c, "GET", "/api/v1/ecosystems/"+path+extra, nil, &page); code != 200 {
					t.Fatal(path, code)
				}
				return page
			}
			full := get("")
			for _, v := range full["items"].([]any) {
				v.(map[string]any)["older"] = []any{}
			}
			if got := get("&summary=1"); !reflect.DeepEqual(got, full) {
				t.Fatalf("summary mismatch %s", path)
			}
		}
	}
}

func TestSearchLimitTies(t *testing.T) {
	e, _ := ecoFixture(t)
	e.addArtifact("shared", store.FormatPyPI, "xx-b", "1.0", false)
	e.addArtifact("shared", store.FormatPyPI, "xx-a", "1.0", false)
	e.addArtifact("privpkg", store.FormatPyPI, "xx-a", "2.0", false)
	e.addArtifact("pubpkg", store.FormatPyPI, "xx-c", "1.0", false)
	for _, tc := range []struct {
		c    cred
		name string
	}{{alice, "privpkg"}, {bob, "shared"}, {anon, "pubpkg"}} {
		var res struct{ Items []artifactView }
		if code := e.do(tc.c, "GET", "/api/v1/search?q=xx-&limit=1", nil, &res); code != 200 || len(res.Items) != 1 || res.Items[0].Project != tc.name || res.Items[0].Tags == nil {
			t.Fatalf("limit %v %+v", code, res.Items)
		}
	}
}

func TestSearchEqualNameAcrossCutoff(t *testing.T) {
	e, _ := ecoFixture(t)
	a := e.addArtifact("privpkg", store.FormatPyPI, "edge", "2", false)
	b := e.addArtifact("shared", store.FormatPyPI, "edge", "1", false)
	ctx := t.Context()
	for i, art := range []*store.Artifact{a, b} {
		if _, err := e.d.Store.DB.ExecContext(ctx, "UPDATE artifacts SET updated_at=? WHERE id=?", time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC), art.ID); err != nil {
			t.Fatal(err)
		}
	}
	var page struct{ Items []artifactView }
	if code := e.do(alice, "GET", "/api/v1/search?q=edge&format=pypi&limit=1", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].ID != b.ID {
		t.Fatalf("newer match lost at cutoff: %d %+v", code, page.Items)
	}
}

func TestSearchBatchedDockerTags(t *testing.T) {
	e, _ := ecoFixture(t)
	for _, name := range []string{"batch-one", "batch-two"} {
		e.addArtifact("shared", store.FormatDocker, name, "sha256:"+name, false)
	}
	e.addArtifact("shared", store.FormatPyPI, "batch-three", "1.0", false)
	var page struct{ Items []artifactView }
	if code := e.do(alice, "GET", "/api/v1/search?q=batch-", nil, &page); code != 200 || len(page.Items) != 3 {
		t.Fatalf("unexpected result %d %+v", code, page.Items)
	}
	for _, item := range page.Items {
		want := []string{}
		if item.Format == store.FormatDocker {
			want = []string{"latest", "v1"}
		}
		if !reflect.DeepEqual(item.Tags, want) {
			t.Fatalf("%s tags %v, want %v", item.Name, item.Tags, want)
		}
	}
}

func TestSearchLimitUsesLatestUpdateWithinProject(t *testing.T) {
	e, _ := ecoFixture(t)
	a := e.addArtifact("shared", store.FormatPyPI, "same-name", "1", false)
	b := e.addArtifact("shared", store.FormatPyPI, "same-name", "2", false)
	for i, art := range []*store.Artifact{a, b} {
		created := time.Date(2026, 1, i+1, 0, 0, 0, 0, time.UTC)
		updated := time.Date(2026, 2, 2-i, 0, 0, 0, 0, time.UTC)
		if _, err := e.d.Store.DB.ExecContext(t.Context(), "UPDATE artifacts SET created_at=?, updated_at=? WHERE id=?", created, updated, art.ID); err != nil {
			t.Fatal(err)
		}
	}
	var page struct{ Items []artifactView }
	if code := e.do(alice, "GET", "/api/v1/search?q=same-name&limit=1", nil, &page); code != 200 || len(page.Items) != 1 || page.Items[0].ID != a.ID {
		t.Fatalf("latest update lost: %d %+v", code, page.Items)
	}
}

func TestCatalogSummaryPageScopeAndTotals(t *testing.T) {
	e, _ := ecoFixture(t)
	for _, project := range []string{"shared", "privpkg", "pubpkg"} {
		for _, name := range []string{"left", "middle", "right"} {
			e.addArtifact(project, store.FormatPyPI, name, "1.0", false)
			e.addArtifact(project, store.FormatPyPI, name, "2.0rc1", false)
		}
	}
	for _, who := range []cred{anon, alice, bob} {
		for _, page := range []string{"1", "2", "3", "99"} {
			read := func(suffix string) map[string]any {
				t.Helper()
				var result map[string]any
				if status := e.do(who, "GET", "/api/v1/ecosystems/python/packages?sort=name&page_size=1&page="+page+suffix, nil, &result); status != 200 {
					t.Fatal(status)
				}
				return result
			}
			full := read("")
			for _, item := range full["items"].([]any) {
				item.(map[string]any)["older"] = []any{}
			}
			if got := read("&summary=1"); !reflect.DeepEqual(got, full) {
				t.Fatalf("scope %s page %s: got %+v, want %+v", who.user, page, got, full)
			}
		}
	}
}

func TestComposerDeferredUsage(t *testing.T) {
	e, _ := ecoFixture(t)
	const path = "/api/v1/ecosystems/php/packages"
	read := func(who cred, suffix string) map[string]any {
		t.Helper()
		var result map[string]any
		if status := e.do(who, "GET", path+suffix, nil, &result); status != 200 {
			t.Fatal(status)
		}
		return result
	}
	for _, who := range []cred{alice, bob, anon} {
		for _, suffix := range []string{"", "&page_size=1", "&page_size=1&page=2", "&sort=usage", "&sort=updated", "&q=log", "&vulnerable=1"} {
			url := "?summary=1" + suffix
			expected := read(who, url)
			for _, raw := range expected["items"].([]any) {
				item := raw.(map[string]any)
				if item["used_by"] == nil {
					t.Fatal("missing usage")
				}
				item["used_by"] = nil
			}
			if got := read(who, url+"&usage=0"); !reflect.DeepEqual(got, expected) {
				t.Fatalf("unexpected page %s", url)
			}
		}
	}
	if read(bob, "/acme/log")["used_by"] == nil {
		t.Fatal("missing package detail")
	}
	const url = "?summary=1&usage=0"
	before := read(bob, url)
	e.addArtifact("shared", store.FormatComposer, "acme/log", "12.0.0", false)
	after := read(bob, url)
	if reflect.DeepEqual(before, after) || after["items"].([]any)[0].(map[string]any)["latest"].(map[string]any)["version"] != "12.0.0" {
		t.Fatal("publication not visible")
	}
}

func TestConcurrentComposerPage(t *testing.T) {
	e, _ := ecoFixture(t)
	for _, name := range []string{"z", "a", "b"} {
		e.addArtifact("pubpkg", store.FormatComposer, "lib/"+name, "1.0.0", false)
	}
	for i := range 10 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			local := *e
			local.t = t
			var res ecoPage
			if code := local.do(anon, "GET", "/api/v1/ecosystems/php/packages?summary=1&usage=0", nil, &res); code != 200 || len(res.Items) != 3 || res.Items[0].Name != "lib/a" || res.Items[2].Name != "lib/z" {
				t.Fatalf("unexpected page %d %+v", code, res)
			}
		})
	}
}
