package api

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"anchorage/internal/store"
)

func TestComposerOrder(t *testing.T) {
	var arts []*store.Artifact
	for i, v := range []string{"dev-x", "1.08", "1.0", "v1", "dev-main", "bad", "2.0-beta", "2.0-RC1", "1.0-p1", "2.0-dev", "1.0", "1.x-dev", "2.0-rc.11", "2.0.0-beta9", "v1.0", "1.2.3.4", "1.2.3.4-dev", "v1.2.3.4"} {
		arts = append(arts, &store.Artifact{Name: "a/b", Version: v, ID: int64(i + 1), CreatedAt: time.Unix(int64(i%3), 0)})
	}
	got := groupPackages(store.EcosystemPHP, arts)[0]
	sort.SliceStable(arts, func(i, j int) bool {
		return newerArtifact(store.EcosystemPHP, packageVersion(arts[i]), packageVersion(arts[j]), nil)
	})
	for i, a := range arts {
		if got.arts[i] != a {
			t.Fatalf("position %d: got %d, want %d", i, got.arts[i].ID, a.ID)
		}
	}
	if got.latestArt().ID != 18 {
		t.Fatal(got.latestArt())
	}
}

func BenchmarkComposerOrder(b *testing.B) {
	arts := make([]*store.Artifact, 1000)
	for i := range arts {
		arts[i] = &store.Artifact{Name: "zz/review", Version: fmt.Sprintf("1.0.%d", i*733%1000), ID: int64(i + 1)}
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		groupPackages(store.EcosystemPHP, arts)
	}
}

func TestConcurrentComposerDetailScopes(t *testing.T) {
	e, _ := ecoFixture(t)
	for i := range 12 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			local := *e
			local.t = t
			user, versions, downloads := bob, 3, 2
			if i%2 == 0 {
				user, versions, downloads = admin, 4, 4
			}
			var item ecoItem
			status := local.do(user, "GET", "/api/v1/ecosystems/php/packages/acme/log", nil, &item)
			if status != 200 || len(item.Versions) != versions || len(item.RecentDownloads) != downloads || (item.Versions[0].Version == "9.0.0") != (i%2 == 0) {
				t.Fatalf("status %d, versions %d, downloads %d", status, len(item.Versions), len(item.RecentDownloads))
			}
		})
	}
}
