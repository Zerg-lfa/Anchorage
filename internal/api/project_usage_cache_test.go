package api

import (
	"context"
	"net/http/httptest"
	"testing"
	"time"

	"anchorage/internal/app"
	"anchorage/internal/store"
	"anchorage/internal/store/storetest"
)

func seedProject(t *testing.T, s *store.Store, name string, size int64) int64 {
	t.Helper()
	ctx := context.Background()
	p := &store.Project{Name: name}
	if err := s.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	if size > 0 {
		a := &store.Artifact{ProjectID: p.ID, Format: store.FormatPyPI, Name: name + "-pkg", Version: "1.0.0", Size: size}
		if err := s.UpsertArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	return p.ID
}

// Within the TTL the aggregates are memoized: a change written to the store
// afterwards is not reflected until the cache is refreshed. This is the whole
// point — the projects list must not re-scan the artifacts table on every hit.
func TestProjectAggCacheMemoizes(t *testing.T) {
	old := projectAggTTL
	projectAggTTL = time.Minute
	t.Cleanup(func() { projectAggTTL = old })

	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	pid := seedProject(t, st, "alpha", 1000)

	c := newProjectAggCache()
	a1, err := c.get(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if a1.usage[pid] != 1000 {
		t.Fatalf("cold usage = %d, want 1000", a1.usage[pid])
	}

	// Change the store; a fresh cache hit must still return the old numbers.
	if err := st.UpsertArtifact(ctx, &store.Artifact{ProjectID: pid, Format: store.FormatPyPI, Name: "extra", Version: "1.0.0", Size: 500}); err != nil {
		t.Fatal(err)
	}
	a2, err := c.get(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if a2 != a1 {
		t.Fatal("expected the memoized pointer within TTL")
	}
	if a2.usage[pid] != 1000 {
		t.Fatalf("memoized usage = %d, want the stale 1000", a2.usage[pid])
	}
}

// With the cache disabled (TTL 0) every call recomputes and reflects the
// current store.
func TestProjectAggCacheDisabled(t *testing.T) {
	old := projectAggTTL
	projectAggTTL = 0
	t.Cleanup(func() { projectAggTTL = old })

	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	pid := seedProject(t, st, "alpha", 1000)

	c := newProjectAggCache()
	if a, err := c.get(ctx, st); err != nil || a.usage[pid] != 1000 {
		t.Fatalf("first get: usage=%v err=%v", a.usage[pid], err)
	}
	if err := st.UpsertArtifact(ctx, &store.Artifact{ProjectID: pid, Format: store.FormatPyPI, Name: "extra", Version: "1.0.0", Size: 500}); err != nil {
		t.Fatal(err)
	}
	a, err := c.get(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if a.usage[pid] != 1500 {
		t.Fatalf("disabled cache usage = %d, want fresh 1500", a.usage[pid])
	}
}

// A stale (expired) cache is served immediately and refreshed in the
// background, so only the first load after start is slow.
func TestProjectAggCacheStaleWhileRevalidate(t *testing.T) {
	old := projectAggTTL
	projectAggTTL = 20 * time.Millisecond
	t.Cleanup(func() { projectAggTTL = old })

	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	ctx := context.Background()
	pid := seedProject(t, st, "alpha", 1000)

	c := newProjectAggCache()
	a1, err := c.get(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	// Let it go stale, then change the store.
	time.Sleep(40 * time.Millisecond)
	if err := st.UpsertArtifact(ctx, &store.Artifact{ProjectID: pid, Format: store.FormatPyPI, Name: "extra", Version: "1.0.0", Size: 500}); err != nil {
		t.Fatal(err)
	}
	// The stale hit returns the old value immediately...
	a2, err := c.get(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	if a2 != a1 {
		t.Fatal("stale hit should return the old cached value immediately")
	}
	// ...and the background refresh eventually updates the cache.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if v, _ := c.cached(); v != nil && v.usage[pid] == 1500 {
			break
		}
		if time.Now().After(deadline) {
			v, _ := c.cached()
			t.Fatalf("background refresh did not update cache; usage=%d", v.usage[pid])
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOverviewWarmupExpiresBeforeFirstRead(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := New(&app.Deps{Store: st})
	pid := seedProject(t, st, "warm", 1000)
	m.WarmProjectOverview(t.Context())
	if m.agg.value == nil || m.agg.value.usage[pid] != 1000 {
		t.Fatal("missing startup snapshot")
	}
	later := seedProject(t, st, "later", 222)
	m.agg.expiry = time.Now().Add(-time.Minute)
	got, err := m.agg.get(t.Context(), st)
	if err != nil || got.usage[later] != 222 {
		t.Fatalf("first read %v: %v", got, err)
	}
}

func TestOverviewWarmupCancelled(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := New(&app.Deps{Store: st})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	m.WarmProjectOverview(ctx)
	if m.agg.value != nil {
		t.Fatal("cancelled warmup cached results")
	}
	if _, err := m.agg.get(t.Context(), st); err != nil {
		t.Fatal(err)
	}
}

func TestProjectSummaryUsesOnlyFreshOverview(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id := seedProject(t, st, "snapshot", 500)
	m := New(&app.Deps{Store: st})
	ctx := t.Context()
	p, err := st.GetProject(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	check := func(method, path string, want int64) {
		t.Helper()
		v, err := m.projectView(httptest.NewRequestWithContext(ctx, method, path, nil), p, "")
		if err != nil || v.UsageBytes != want {
			t.Fatalf("%s %s got %+v %v", method, path, v, err)
		}
	}
	check("GET", "/?summary=1", 500)
	m.agg.store(&projectAggregates{usage: map[int64]int64{id: 100}, counts: map[int64]*store.ArtifactCounts{id: store.ZeroArtifactCounts()}}, false)
	check("GET", "/?summary=1", 100)
	check("GET", "/", 500)
	check("PUT", "/?summary=1", 500)
	m.agg.expiry = time.Now().Add(-time.Minute)
	check("GET", "/?summary=1", 500)
}

func TestProjectAggRefreshAhead(t *testing.T) {
	st, err := storetest.Open(t)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id := seedProject(t, st, "soon", 500)
	c := newProjectAggCache()
	first := &projectAggregates{}
	c.store(first, false)
	c.expiry = time.Now().Add(projectAggTTL / 5)
	if got, err := c.get(t.Context(), st); err != nil || got != first {
		t.Fatalf("got %v err %v", got, err)
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		c.mu.Lock()
		done := !c.refreshing && c.value.usage[id] == 500
		c.mu.Unlock()
		if done {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("missing refreshed summary")
}
