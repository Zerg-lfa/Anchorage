package api

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"anchorage/internal/store"
)

func TestOverviewCacheVisibilityAndWrites(t *testing.T) {
	e, arts := ecoFixture(t)
	ctx := t.Context()
	s := e.d.Store
	check := func(c cred, want int64) {
		t.Helper()
		var list []ecosystemView
		if code := e.do(c, "GET", "/api/v1/ecosystems", nil, &list); code != 200 || len(list) == 0 || list[0].Versions != want {
			t.Fatalf("want %d versions, got %d %+v", want, code, list)
		}
	}
	check(alice, 5)
	a := arts["privpkg:acme/secret@1.0.0"]
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM artifacts WHERE id=?", a.ID); err != nil {
		t.Fatal(err)
	}
	check(alice, 5)
	check(bob, 3)
	check(anon, 0)
	b := e.addArtifact("privpkg", store.FormatComposer, "acme/new", "2.0.0", false)
	check(alice, 5)
	e.addArtifact("privpkg", store.FormatComposer, "acme/new", "2.1.0", false)
	check(alice, 6)
	if err := s.DeleteArtifact(ctx, b.ID); err != nil {
		t.Fatal(err)
	}
	check(alice, 5)
	next := *b
	next.ID = 0
	next.Version = "3.0.0"
	if err := s.PublishArtifact(ctx, &next, []*store.ArtifactFile{{Filename: "new.zip", BlobKey: "test"}}); err != nil {
		t.Fatal(err)
	}
	check(alice, 6)
	if err := s.RemoveMember(ctx, a.ProjectID, e.userID(alice.user)); err != nil {
		t.Fatal(err)
	}
	check(alice, 3)
}

func TestOverviewCacheBounds(t *testing.T) {
	var c overviewCache
	k := scopeKey([]int64{9, 3}, 0)
	if k != scopeKey([]int64{3, 9}, 0) || k == scopeKey([]int64{3, 8}, 0) {
		t.Fatal("invalid visibility key")
	}
	calls := 0
	load := func() ([]versionSummary, error) { calls++; return []versionSummary{{versions: int64(calls)}}, nil }
	check := func(key overviewKey, want int) {
		t.Helper()
		v, err := c.get(t.Context(), key, load)
		if err != nil || v[0].versions != int64(want) {
			t.Fatalf("got %v %v", v, err)
		}
	}
	check(k, 1)
	check(k, 1)
	c.entries[k].expires = time.Now()
	check(k, 2)
	for i := 1; i <= overviewScopes; i++ {
		check(scopeKey([]int64{int64(i)}, 1), i+2)
	}
	if len(c.entries) != overviewScopes || c.entries[k] != nil {
		t.Fatal("eviction")
	}
	_, err := c.get(t.Context(), k, func() ([]versionSummary, error) { return nil, store.ErrConflict })
	if err != store.ErrConflict || c.entries[k] != nil {
		t.Fatal("cached error")
	}
	_, err = c.get(t.Context(), k, func() ([]versionSummary, error) { return []versionSummary{{latest: make([]int64, overviewIDs+1)}}, nil })
	if err != nil || c.entries[k] != nil {
		t.Fatal("oversize entry")
	}
}

func TestOverviewCacheConcurrent(t *testing.T) {
	var c overviewCache
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	load := func() ([]versionSummary, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		<-release
		return []versionSummary{{versions: 7}}, nil
	}
	done := make(chan error, 10)
	for range 10 {
		go func() {
			v, err := c.get(t.Context(), overviewKey{}, load)
			if err == nil && v[0].versions != 7 {
				err = store.ErrConflict
			}
			done <- err
		}()
	}
	<-started
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := c.get(ctx, overviewKey{}, load)
	v, otherErr := c.get(t.Context(), overviewKey{revision: 1}, func() ([]versionSummary, error) { return []versionSummary{{versions: 8}}, nil })
	close(release)
	if err != context.Canceled || otherErr != nil || v[0].versions != 8 {
		t.Fatal("cancellation or revision isolation")
	}
	for range 10 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != 1 {
		t.Fatal(calls.Load())
	}
}

type overviewWaitContext struct {
	context.Context
	waiting chan struct{}
}

func (c overviewWaitContext) Done() <-chan struct{} {
	select {
	case <-c.waiting:
	default:
		close(c.waiting)
	}
	return c.Context.Done()
}

func TestOverviewCacheFailedLeader(t *testing.T) {
	for _, failure := range []error{store.ErrConflict, context.Canceled} {
		var c overviewCache
		ctx := overviewWaitContext{t.Context(), make(chan struct{})}
		started := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := c.get(t.Context(), overviewKey{}, func() ([]versionSummary, error) {
				close(started)
				<-ctx.waiting
				return nil, failure
			})
			done <- err
		}()
		<-started
		load := func() ([]versionSummary, error) { return []versionSummary{{versions: 1}}, nil }
		_, err := c.get(ctx, overviewKey{}, load)
		if <-done != failure || failure == store.ErrConflict && err != failure || failure == context.Canceled && err != nil {
			t.Fatalf("leader %v waiter %v", failure, err)
		}
		if _, err = c.get(t.Context(), overviewKey{}, load); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOverviewCacheLiveFindings(t *testing.T) {
	e, arts := ecoFixture(t)
	check := func(want int64) {
		t.Helper()
		var list []ecosystemView
		if code := e.do(alice, "GET", "/api/v1/ecosystems", nil, &list); code != 200 || len(list) == 0 || list[0].Vulnerable != want {
			t.Fatalf("want %d vulnerable packages, got %d %+v", want, code, list)
		}
	}
	check(0)
	report := &store.ScanReport{ArtifactID: arts["privpkg:acme/secret@1.0.0"].ID, Scanner: "osv", Status: store.ScanSuccess, Summary: map[string]int{"HIGH": 1}}
	if err := e.d.Store.CreateScanReport(t.Context(), report); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := e.d.Store.DeleteScanReport(t.Context(), report.ID); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestOverviewFirstSuccessfulScan(t *testing.T) {
	e, arts := ecoFixture(t)
	ctx := t.Context()
	s := e.d.Store
	if _, err := s.DB.ExecContext(ctx, "DELETE FROM scan_reports"); err != nil {
		t.Fatal(err)
	}
	check := func(who cred, packages, versions, vulnerable int64) {
		t.Helper()
		var list []ecosystemView
		if code := e.do(who, "GET", "/api/v1/ecosystems", nil, &list); code != 200 {
			t.Fatalf("status %d", code)
		}
		for _, v := range list {
			if v.Format == store.FormatComposer {
				if v.Packages != packages || v.Versions != versions || v.Vulnerable != vulnerable {
					t.Fatalf("unexpected counts %+v", v)
				}
				return
			}
		}
		t.Fatal("composer missing")
	}
	check(alice, 2, 5, 0)
	check(bob, 1, 3, 0)
	check(anon, 0, 0, 0)
	rep := &store.ScanReport{ArtifactID: arts["shared:acme/log@1.10.0"].ID, Scanner: "osv", Status: store.ScanSuccess, Summary: map[string]int{"HIGH": 1}}
	if err := s.CreateScanReport(ctx, rep); err != nil {
		t.Fatal(err)
	}
	check(bob, 1, 3, 1)
	check(alice, 2, 5, 0)
	for range 9 {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO scan_reports(artifact_id,scanner,status,created_at,summary)
			SELECT artifact_id,scanner,status,created_at,summary FROM scan_reports`); err != nil {
			t.Fatal(err)
		}
	}
	check(bob, 1, 3, 1)
	check(alice, 2, 5, 0)
}

func TestOverviewCountsAcrossProjectBatches(t *testing.T) {
	e, arts := ecoFixture(t)
	ctx := t.Context()
	if _, err := e.d.Store.DB.ExecContext(ctx, "DELETE FROM scan_reports"); err != nil {
		t.Fatal(err)
	}
	first := arts["shared:acme/log@1.10.0"].ProjectID
	last := arts["privpkg:acme/log@9.0.0"].ProjectID
	if first > last {
		t.Fatal("unexpected project order")
	}
	ids := make([]int64, 500)
	for i := range ids {
		ids[i] = int64(i - 500)
	}
	ids[499] = first
	m := &Module{d: e.d}
	for _, tc := range []struct {
		ids                []int64
		versions, packages int64
	}{
		{nil, 0, 0},
		{ids, 3, 1},
		{append(ids, last), 5, 2},
	} {
		summaries, err := m.overviewVersions(ctx, tc.ids)
		if err != nil {
			t.Fatal(err)
		}
		for i, eco := range store.Ecosystems {
			if eco.Format == store.FormatComposer && (summaries[i].versions != tc.versions || summaries[i].packages != tc.packages) {
				t.Fatalf("%d projects: %+v", len(tc.ids), summaries[i])
			}
		}
	}
}

func TestOverviewScannedNamesAcrossLargeScope(t *testing.T) {
	e, arts := ecoFixture(t)
	ctx := t.Context()
	s := e.d.Store
	m := &Module{d: e.d}
	shared := arts["shared:acme/log@1.10.0"].ProjectID
	private := arts["privpkg:acme/log@9.0.0"].ProjectID
	for range 10 {
		if _, err := s.DB.ExecContext(ctx, `INSERT INTO scan_reports(artifact_id,scanner,status,created_at,summary)
			SELECT artifact_id,scanner,status,created_at,summary FROM scan_reports`); err != nil {
			t.Fatal(err)
		}
	}
	ids := make([]int64, 501)
	for i := range ids {
		ids[i] = int64(i - 501)
	}
	ids[0], ids[500] = shared, private
	check := func(scope []int64, versions, packages int64, want ...int64) {
		t.Helper()
		got, err := m.overviewVersions(ctx, scope)
		if err != nil {
			t.Fatal(err)
		}
		for i, eco := range store.Ecosystems {
			if eco.Format == store.FormatComposer {
				v := got[i]
				v.latest = slices.Sorted(slices.Values(v.latest))
				slices.Sort(want)
				if v.versions != versions || v.packages != packages || !slices.Equal(v.latest, want) {
					t.Fatalf("got %+v, want %d versions, %d packages and IDs %v", v, versions, packages, want)
				}
				return
			}
		}
		t.Fatal("composer missing")
	}
	check(ids, 5, 2, arts["privpkg:acme/log@9.0.0"].ID)
	check([]int64{shared}, 3, 1, arts["shared:acme/log@1.10.0"].ID)
	check([]int64{private}, 2, 2)
	rep := &store.ScanReport{ArtifactID: arts["privpkg:acme/secret@1.0.0"].ID, Scanner: "osv", Status: store.ScanSuccess}
	if err := s.CreateScanReport(ctx, rep); err != nil {
		t.Fatal(err)
	}
	check(ids, 5, 2, arts["privpkg:acme/log@9.0.0"].ID)
	rep.Summary = map[string]int{"HIGH": 1}
	if err := s.UpdateScanReport(ctx, rep); err != nil {
		t.Fatal(err)
	}
	check(ids, 5, 2, arts["privpkg:acme/log@9.0.0"].ID, rep.ArtifactID)
	if err := s.DeleteScanReport(ctx, rep.ID); err != nil {
		t.Fatal(err)
	}
	check(ids, 5, 2, arts["privpkg:acme/log@9.0.0"].ID)
}

func TestOverviewManyDistinctFindings(t *testing.T) {
	e, arts := ecoFixture(t)
	s := e.d.Store
	ctx := t.Context()
	project := arts["privpkg:acme/secret@1.0.0"].ProjectID
	_, err := s.DB.ExecContext(ctx, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<1100)
		INSERT INTO artifacts(project_id,format,name,version,created_at,updated_at)
		SELECT ?, ?, 'bulk-'||i, '1.0.0', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP FROM seq`, project, store.FormatPyPI)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.DB.ExecContext(ctx, `INSERT INTO scan_reports(artifact_id,scanner,status,created_at,summary)
		SELECT id, 'osv', ?, CURRENT_TIMESTAMP, '{"HIGH":1}' FROM artifacts WHERE project_id=? AND format=?`, store.ScanSuccess, project, store.FormatPyPI)
	if err != nil {
		t.Fatal(err)
	}
	check := func(who cred, want int64) {
		t.Helper()
		var list []ecosystemView
		if code := e.do(who, "GET", "/api/v1/ecosystems", nil, &list); code != 200 {
			t.Fatalf("status %d", code)
		}
		for _, v := range list {
			if v.Format == store.FormatPyPI {
				if v.Vulnerable != want {
					t.Fatalf("want %d vulnerable packages, got %+v", want, v)
				}
				return
			}
		}
		t.Fatal("python missing")
	}
	check(alice, 1100)
	check(bob, 0)
	e.addArtifact("shared", store.FormatPyPI, "bulk-1001", "2.0.0", false)
	check(alice, 1099)
	check(bob, 0)
}
