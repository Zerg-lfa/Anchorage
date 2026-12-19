package api

import (
	"context"
	"sync"
	"time"

	"anchorage/internal/store"

	"golang.org/x/sync/singleflight"
)

// projectAggTTL is how long the projects-list aggregates (per-project usage
// and artifact counts) may be served from memory before a recompute. These
// numbers drive the quota bars and counts on the overview / projects list,
// which every user hits on sign-in; computing them from scratch on each load
// scans the whole artifacts table (docker layer dedup, top-level image
// detection) and takes seconds on a large registry. A few seconds of
// staleness on an overview is fine; the per-project detail pages still read
// live values. Set to 0 to disable the cache (always recompute). A var, not a
// const, so tests can adjust it.
var projectAggTTL = 15 * time.Second

// projectAggregates holds the two global, user-independent maps the projects
// list needs. Both are keyed by project ID; a project absent from a map has
// zero usage / zero counts.
type projectAggregates struct {
	usage  map[int64]int64
	counts map[int64]*store.ArtifactCounts
}

// projectAggCache memoizes projectAggregates for projectAggTTL and coalesces
// concurrent recomputes with singleflight, so a burst of overview loads (page
// + sidebar, several users) pays the expensive scan once rather than running
// it in parallel and contending on the database.
type projectAggCache struct {
	flight singleflight.Group

	mu         sync.Mutex
	value      *projectAggregates
	expiry     time.Time
	prefetched bool
}

func newProjectAggCache() *projectAggCache { return &projectAggCache{} }

// cached returns the stored aggregates (even if stale) and whether they are
// still fresh.
func (c *projectAggCache) cached() (v *projectAggregates, fresh bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	fresh = c.value != nil && time.Now().Before(c.expiry)
	if c.prefetched {
		if !fresh {
			c.value = nil
		}
		c.prefetched = false
	}
	return c.value, fresh
}

func (c *projectAggCache) store(v *projectAggregates, prefetched bool) {
	c.mu.Lock()
	c.value = v
	c.prefetched = prefetched
	c.expiry = time.Now().Add(projectAggTTL)
	c.mu.Unlock()
}

func (m *Module) WarmProjectOverview(ctx context.Context) {
	if projectAggTTL <= 0 {
		return
	}
	if _, err := m.agg.compute(ctx, m.d.Store, true); err != nil && ctx.Err() == nil && m.d.Log != nil {
		m.d.Log.Warn("project overview warmup failed", "error", err)
	}
}

func (c *projectAggCache) compute(ctx context.Context, s *store.Store, prefetch bool) (*projectAggregates, error) {
	v, err, _ := c.flight.Do("projects", func() (any, error) {
		usage, counts, err := s.ProjectUsageAndCounts(ctx)
		if err != nil {
			return nil, err
		}
		agg := &projectAggregates{usage: usage, counts: counts}
		if projectAggTTL > 0 {
			c.store(agg, prefetch)
		}
		return agg, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*projectAggregates), nil
}

// get returns the aggregates. Fresh cache is served immediately. A stale but
// present cache is served immediately too, with a background refresh kicked
// off (stale-while-revalidate), so only the very first load after start pays
// the full scan. A cold cache computes synchronously.
func (c *projectAggCache) get(ctx context.Context, s *store.Store) (*projectAggregates, error) {
	if projectAggTTL <= 0 {
		return c.compute(ctx, s, false)
	}
	v, fresh := c.cached()
	if fresh {
		return v, nil
	}
	if v != nil {
		// Serve stale now; refresh in the background (detached from this
		// request's lifetime). singleflight collapses parallel refreshes.
		go c.compute(context.WithoutCancel(ctx), s, false)
		return v, nil
	}
	return c.compute(ctx, s, false)
}
