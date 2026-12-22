package api

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"anchorage/internal/store"
)

const (
	overviewTTL    = 15 * time.Second
	overviewScopes = 32
	overviewIDs    = 16384
)

type overviewKey struct {
	global   bool
	scope    [32]byte
	revision uint64
}

func scopeKey(ids []int64, revision uint64) overviewKey {
	slices.Sort(ids)
	h := sha256.New()
	var buf [8]byte
	for _, id := range ids {
		binary.LittleEndian.PutUint64(buf[:], uint64(id))
		h.Write(buf[:])
	}
	var key overviewKey
	h.Sum(key.scope[:0])
	key.revision = revision
	return key
}

type versionSummary struct {
	revision         uint64
	vulnerable       int64
	packages         int64
	versions         int64
	latest           []int64
	composerFindings []int64
}

type overviewEntry struct {
	err       error
	ready     chan struct{}
	expires   time.Time
	summaries []versionSummary
}

type overviewCache struct {
	flight  singleflight.Group
	mu      sync.Mutex
	entries map[overviewKey]*overviewEntry
}

func (c *overviewCache) get(ctx context.Context, key overviewKey, load func() ([]versionSummary, error)) ([]versionSummary, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.mu.Lock()
		now := time.Now()
		if e := c.entries[key]; e != nil {
			if e.ready != nil {
				ready := e.ready
				c.mu.Unlock()
				select {
				case <-ready:
					if e.err != nil {
						return nil, e.err
					}
					if e.summaries != nil && time.Now().Before(e.expires) {
						return e.summaries, nil
					}
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if now.Before(e.expires) {
				c.mu.Unlock()
				return e.summaries, nil
			}
			delete(c.entries, key)
		}
		if c.entries == nil {
			c.entries = make(map[overviewKey]*overviewEntry)
		}
		if len(c.entries) >= overviewScopes {
			var oldest *overviewEntry
			var victim overviewKey
			for k, e := range c.entries {
				if e.ready == nil && (oldest == nil || e.expires.Before(oldest.expires)) {
					oldest, victim = e, k
				}
			}
			if oldest == nil {
				c.mu.Unlock()
				return load()
			}
			delete(c.entries, victim)
		}
		e := &overviewEntry{ready: make(chan struct{}), expires: now.Add(overviewTTL)}
		c.entries[key] = e
		c.mu.Unlock()
		keep := false
		defer func() {
			c.mu.Lock()
			if !keep {
				delete(c.entries, key)
			}
			close(e.ready)
			e.ready = nil
			c.mu.Unlock()
		}()
		result, err := load()
		if err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			e.err = err
		}
		if err == nil {
			size := 0
			for _, s := range result {
				size += cap(s.latest) + cap(s.composerFindings)
			}
			e.summaries = result
			keep = size <= overviewIDs
		}
		return result, err
	}
}

func (m *Module) overviewVersions(ctx context.Context, ids []int64) ([]versionSummary, error) {
	return m.scopedOverview(ctx, ids, false)
}

var errOverviewChanged = errors.New("catalog changed during summary")

func (m *Module) scopedOverview(ctx context.Context, ids []int64, global bool) ([]versionSummary, error) {
	s := m.d.Store
	revision, err := s.CatalogRevision(ctx)
	if err != nil {
		return nil, err
	}
	key := scopeKey(ids, revision)
	key.global = global
	result, err := m.overview.get(ctx, key, func() ([]versionSummary, error) {
		scanned, err := s.OverviewScanCandidates(ctx, ids)
		if err != nil {
			return nil, err
		}
		var totals map[string]store.CatalogTotals
		if global {
			totals = s.MaterializedCatalog(ctx, ids, revision)
		}
		out := make([]versionSummary, len(store.Ecosystems))
		for i, e := range store.Ecosystems {
			filter := scanned
			if e.ID == store.EcosystemNode {
				filter = nil
			}
			v := &out[i]
			v.revision = revision
			err := s.VisitFormatVersions(ctx, e.Format, ids, filter, v.collector(e.ID))
			if err != nil {
				return nil, err
			}
			if filter != nil && totals != nil {
				counts := totals[e.Format]
				v.versions, v.packages = counts.Versions, counts.Packages
			} else if filter != nil {
				v.versions, v.packages, err = s.CountFormatVersions(ctx, e.Format, ids)
				if err != nil {
					return nil, err
				}
			}
			reports, err := s.LatestSuccessfulScanReports(ctx, v.latest)
			if err != nil {
				return nil, err
			}
			for id, report := range reports {
				if hasFindings(report) {
					v.vulnerable++
					if e.Format == store.FormatComposer {
						v.composerFindings = append(v.composerFindings, id)
					}
				}
			}
		}
		if totals != nil {
			current, err := s.CatalogRevision(ctx)
			if err != nil {
				return nil, err
			}
			if current != revision {
				return nil, errOverviewChanged
			}
		}
		return out, nil
	})
	if errors.Is(err, errOverviewChanged) {
		return m.overviewVersions(ctx, ids)
	}
	return result, err
}
