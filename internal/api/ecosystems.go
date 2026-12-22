package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"anchorage/internal/app"
	"anchorage/internal/auth"
	"anchorage/internal/packages/composer"
	"anchorage/internal/packages/goproxy"
	"anchorage/internal/packages/npm"
	"anchorage/internal/packages/pypi"
	"anchorage/internal/store"
)

// Packages by ecosystem (PHP / Go / Python): packages aggregated across all
// repositories the caller can read, their versions (newest first by the
// ecosystem's version ordering) and who uses them:
//   - source A: package downloads (package_usage) by project robots — the
//     robot's project is the consumer;
//   - source B: image inventories (image_packages, from Trivy scans).
//
// Visibility: only artifacts, consumer projects, images and download rows
// of projects the caller may read are used, so no name of a project, image
// or principal the caller cannot read appears in a response.

// scanView is the latest scan report of an artifact as shown in lists.
type scanView struct {
	Status     string         `json:"status"`
	Scanner    string         `json:"scanner"`
	FinishedAt *time.Time     `json:"finished_at"`
	Summary    map[string]int `json:"summary"`
	MaxScore   *float64       `json:"max_score"` // highest CVSS score of the findings (null: unknown / none)
}

// severityKeys are always present in scanView.Summary.
var severityKeys = []string{"CRITICAL", "HIGH", "MEDIUM", "LOW", "UNKNOWN"}

func newScanView(r *store.ScanReport) *scanView {
	if r == nil {
		return nil
	}
	sum := make(map[string]int, len(severityKeys))
	for _, k := range severityKeys {
		sum[k] = r.Summary[k]
	}
	return &scanView{Status: r.Status, Scanner: r.Scanner, FinishedAt: r.FinishedAt, Summary: sum, MaxScore: r.MaxScore}
}

// latestScans loads the newest scan report of each artifact in one query.
func (m *Module) latestScans(ctx context.Context, ids []int64) (map[int64]*scanView, error) {
	out := map[int64]*scanView{}
	if len(ids) == 0 {
		return out, nil
	}
	reps, err := m.d.Store.LatestScanReports(ctx, ids)
	if err != nil {
		return nil, err
	}
	for id, r := range reps {
		out[id] = newScanView(r)
	}
	return out, nil
}

// attachScans sets Scan on every item (one query for the whole page).
func (m *Module) attachScans(ctx context.Context, items []*artifactView) error {
	ids := make([]int64, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	scans, err := m.latestScans(ctx, ids)
	if err != nil {
		return err
	}
	for _, it := range items {
		it.Scan = scans[it.ID]
	}
	return nil
}

// ---------- ecosystem helpers ----------

func compareVersions(eco, a, b string) int {
	switch eco {
	case store.EcosystemPython:
		return pypi.CompareVersions(a, b)
	case store.EcosystemPHP:
		return composer.CompareVersions(a, b)
	case store.EcosystemGo:
		return goproxy.CompareVersions(a, b)
	case store.EcosystemNode:
		return npm.CompareVersions(a, b)
	}
	return strings.Compare(a, b)
}

// normalizeVersion returns the ecosystem's normalized form of v, equal for
// versions the ecosystem treats as equal: PEP 440 canonical form ("1.0" and
// "1.0.0" -> "1"), Composer's normalized version ("v6.4.1" -> "6.4.1.0"),
// canonical Go semver. "" when v is not a valid version of the ecosystem.
func normalizeVersion(eco, v string) string {
	if v == "" {
		return ""
	}
	switch eco {
	case store.EcosystemPython:
		n, _ := pypi.CanonicalVersion(v)
		return n
	case store.EcosystemPHP:
		n, err := composer.NormalizeVersion(v)
		if err != nil {
			return ""
		}
		return n
	case store.EcosystemGo:
		if goproxy.ValidVersion(v) {
			return v
		}
	case store.EcosystemNode:
		return npm.CleanVersion(v)
	}
	return ""
}

func sameVersion(eco, a, b string) bool {
	if a == b {
		return true
	}
	na := normalizeVersion(eco, a)
	return na != "" && na == normalizeVersion(eco, b)
}

// stableVersion reports whether v is a stable release under the
// ecosystem's rules: PEP 440 without pre/dev segments; Composer without
// dev-/-dev or alpha/beta/RC stability (patch counts as stable); Go semver
// without a pre-release part (which also excludes pseudo-versions).
func stableVersion(eco, v string) bool {
	switch eco {
	case store.EcosystemPython:
		return pypi.ValidVersion(v) && !pypi.IsPrerelease(v)
	case store.EcosystemPHP:
		n, err := composer.NormalizeVersion(v)
		if err != nil || composer.IsDev(n) {
			return false
		}
		_, suffix, _ := strings.Cut(n, "-")
		return suffix == "" || strings.HasPrefix(suffix, "patch")
	case store.EcosystemGo:
		return goproxy.ValidVersion(v) && !strings.Contains(strings.TrimSuffix(v, "+incompatible"), "-")
	case store.EcosystemNode:
		return npm.ValidVersion(v) && !npm.IsPrerelease(v)
	}
	return true
}

// outdated reports whether version v (as used by a consumer) is older than
// latest under the ecosystem's ordering. Versions that are not valid for
// the ecosystem are never reported outdated.
func outdated(eco, v, latest string) bool {
	if latest == "" || normalizeVersion(eco, v) == "" {
		return false
	}
	return compareVersions(eco, v, latest) < 0
}

func normalizePackageName(eco, name string) string {
	switch eco {
	case store.EcosystemPython:
		return pypi.Normalize(name)
	case store.EcosystemPHP:
		return strings.ToLower(name)
	}
	return name
}

// readableProjects returns the projects the caller may read (visible and
// read permission), by ID and as a list, plus the store.ProjectSet for SQL
// filters (nil for administrators: no restriction). It costs one project
// listing and at most one membership query (R11-7): user roles come from
// ListUserProjectIDs, a project robot's own project from the listing.
func (m *Module) readableProjects(ctx context.Context, p *auth.Principal) (map[int64]*store.Project, []int64, store.ProjectSet, error) {
	all, err := m.d.Store.ListProjects(ctx)
	if err != nil {
		return nil, nil, nil, err
	}
	var can func(*store.Project) bool
	switch {
	case p.ReadsAll():
		can = func(*store.Project) bool { return true }
	case p.Kind == auth.KindUser && p.User != nil:
		roles, err := m.d.Store.ListUserProjectRoles(ctx, p.User.ID)
		if err != nil {
			return nil, nil, nil, err
		}
		var names []string
		for _, rs := range roles {
			for _, r := range rs {
				names = append(names, string(r))
			}
		}
		defs, err := m.d.Auth.Defs(ctx, names...)
		if err != nil {
			return nil, nil, nil, err
		}
		ceiling := p.Ceiling()
		memberRead := ceiling == nil || slices.Contains(ceiling, auth.ActionRead)
		can = func(proj *store.Project) bool {
			if proj.Public || proj.Internal {
				return true
			}
			if !memberRead {
				return false
			}
			for _, r := range roles[proj.ID] {
				if defs.RoleAllows(r, auth.ActionRead) {
					return true
				}
			}
			return false
		}
	case p.Kind == auth.KindRobot && p.Robot != nil:
		rb := p.Robot
		var own *store.Project
		if rb.ProjectID != nil {
			for _, proj := range all {
				if proj.ID == *rb.ProjectID {
					own = proj
				}
			}
		}
		can = func(proj *store.Project) bool {
			if proj.Public {
				return true
			}
			if rb.ProjectID != nil && *rb.ProjectID != proj.ID {
				return auth.ServiceRobotGrant(rb, own, proj)
			}
			// Own project / system robot: decided by the robot's
			// permissions alone (no database access).
			return m.d.Auth.Can(ctx, p, proj, auth.ActionRead)
		}
	default:
		can = func(proj *store.Project) bool { return proj.Public }
	}
	byID := map[int64]*store.Project{}
	ids := []int64{}
	for _, proj := range all {
		if can(proj) {
			byID[proj.ID] = proj
			ids = append(ids, proj.ID)
		}
	}
	var set store.ProjectSet
	if !p.ReadsAll() {
		set = store.ProjectSet(ids)
	}
	return byID, ids, set, nil
}

// ---------- GET /api/v1/ecosystems ----------

type ecosystemView struct {
	store.Ecosystem
	Packages int64 `json:"packages"`
	Versions int64 `json:"versions"`
	// Vulnerable counts packages whose latest version (see pkgGroup.latest)
	// has findings in its newest successful scan — the packages listed
	// with "vulnerable": true.
	Vulnerable int64 `json:"vulnerable"`
	// Frameworks counts packages per framework marker of their latest
	// version (npm: "vue"); absent for ecosystems without markers.
	Frameworks map[string]int64 `json:"frameworks,omitempty"`
}

func packageVersion(a *store.Artifact) store.PackageVersion {
	return store.PackageVersion{ID: a.ID, Name: a.Name, Version: a.Version, CreatedAt: a.CreatedAt}
}

func newerArtifact(eco string, a, b store.PackageVersion, comparisons map[[2]string]int) bool {
	if a.Version != b.Version {
		key := [2]string{a.Version, b.Version}
		c, ok := comparisons[key]
		if !ok {
			c = compareVersions(eco, a.Version, b.Version)
			if comparisons != nil && len(comparisons) < 4096 {
				comparisons[key] = c
			}
		}
		if c != 0 {
			return c > 0
		}
	}
	return newerUpload(a, b)
}

func newerUpload(a, b store.PackageVersion) bool {
	if !a.CreatedAt.Equal(b.CreatedAt) {
		return a.CreatedAt.After(b.CreatedAt)
	}
	return a.ID > b.ID
}

func (v *versionSummary) collector(eco string) func(store.PackageVersion) {
	type candidate struct {
		art    store.PackageVersion
		stable bool
		index  int
	}
	byName := make(map[string]candidate)
	comparisons := make(map[[2]string]int)
	return func(a store.PackageVersion) {
		v.versions++
		best, ok := byName[a.Name]
		if !ok {
			byName[a.Name] = candidate{a, stableVersion(eco, a.Version), len(v.latest)}
			v.latest = append(v.latest, a.ID)
			v.packages++
			return
		}
		newer := newerArtifact(eco, a, best.art, comparisons)
		if !newer && best.stable {
			return
		}
		stable := stableVersion(eco, a.Version)
		if stable && !best.stable || stable == best.stable && newer {
			byName[a.Name] = candidate{a, stable, best.index}
			v.latest[best.index] = a.ID
		}
	}
}

func (m *Module) listEcosystems(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p := principal(r)
	global := p.ReadsAll()
	var ids []int64
	var err error
	if global {
		ids, err = m.d.Store.AllProjectIDs(ctx)
	} else {
		_, ids, _, err = m.readableProjects(ctx, p)
	}
	if err != nil {
		m.internal(w, r, err)
		return
	}
	revision, err := m.d.Store.CatalogRevision(ctx)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	scope := scopeKey(ids, revision)
	key := fmt.Sprintf("%x:%d:%t", scope.scope, scope.revision, global)
	out, err := sharedRead(ctx, &m.overview.flight, key, func() ([]*ecosystemView, error) {
		return m.loadEcosystems(ctx, ids, global)
	})
	if err != nil {
		m.internal(w, r, err)
		return
	}
	app.WriteJSON(w, http.StatusOK, out)
}

func (m *Module) loadEcosystems(ctx context.Context, ids []int64, global bool) ([]*ecosystemView, error) {
	summaries, err := m.scopedOverview(ctx, ids, global)
	if err != nil {
		return nil, err
	}
	out := []*ecosystemView{}
	for i, e := range store.Ecosystems {
		latestIDs := summaries[i].latest
		v := &ecosystemView{Ecosystem: e, Versions: summaries[i].versions, Packages: summaries[i].packages}
		out = append(out, v)
		v.Vulnerable = summaries[i].vulnerable
		if e.ID == store.EcosystemNode {
			if v.Frameworks, err = m.frameworkCounts(ctx, latestIDs); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

func hasFindings(rep *store.ScanReport) bool {
	if rep == nil {
		return false
	}
	for _, n := range rep.Summary {
		if n > 0 {
			return true
		}
	}
	return false
}

// ---------- package views ----------

type versionView struct {
	Version           string    `json:"version"`
	VersionNormalized string    `json:"version_normalized"`
	ArtifactID        int64     `json:"artifact_id"`
	Project           string    `json:"project"`
	PushedAt          time.Time `json:"pushed_at"`
	Size              int64     `json:"size"`
	Scan              *scanView `json:"scan"`
}

// usedVersion is one version a consumer project downloaded.
type usedVersion struct {
	Version           string `json:"version"`
	VersionNormalized string `json:"version_normalized"`
	Outdated          bool   `json:"outdated"` // older than the package's latest
}

type projectUse struct {
	Name     string         `json:"name"`
	Kind     string         `json:"kind"`
	Versions []*usedVersion `json:"versions,omitempty"` // newest first (package-level used_by only)
	// Outdated: the newest version the project downloaded is older than
	// the package's latest (per-version used_by: that version is).
	Outdated bool `json:"outdated"`
}

type imageUse struct {
	Project            string   `json:"project"`
	Repository         string   `json:"repository"`
	Tags               []string `json:"tags"`
	Digest             string   `json:"digest"`
	ArtifactID         int64    `json:"artifact_id"`
	Version            string   `json:"version"`
	VersionNormalized  string   `json:"version_normalized"`
	Outdated           bool     `json:"outdated"`
	InventoryTruncated bool     `json:"inventory_truncated,omitempty"`
}

type usedByView struct {
	Projects []*projectUse `json:"projects"`
	Images   []*imageUse   `json:"images"`
}

type versionDetail struct {
	versionView
	UsedBy *usedByView `json:"used_by"`
}

type downloadView struct {
	// Principal is the user / robot name, or "—" for an anonymized
	// aggregate of principals the caller may not see (Aggregated).
	Principal     string    `json:"principal"`
	PrincipalKind string    `json:"principal_kind"`
	Aggregated    bool      `json:"aggregated,omitempty"`
	Project       *string   `json:"project"`
	Version       string    `json:"version"`
	LastSeen      time.Time `json:"last_seen"`
	Downloads     int64     `json:"downloads"`
}

type packageItem struct {
	Name          string         `json:"name"`
	Latest        *versionView   `json:"latest"`               // newest stable version (newest overall if none is stable)
	LatestAny     *versionView   `json:"latest_any,omitempty"` // newest version when it is a newer pre-release
	VersionsCount int            `json:"versions_count"`
	Older         []*versionView `json:"older"` // every version except latest, newest first
	Repositories  []string       `json:"repositories"`
	UsedBy        *usedByView    `json:"used_by"`
	Vulnerable    bool           `json:"vulnerable"`
	// Frameworks are the framework markers of the latest version (npm: "vue").
	Frameworks []string `json:"frameworks,omitempty"`

	all []*versionView // every version, newest first
}

// packageDetail is the single-package view: the list item plus every
// version with its own used_by, and recent downloads.
type packageDetail struct {
	*packageItem
	Versions        []*versionDetail `json:"versions"`
	RecentDownloads []*downloadView  `json:"recent_downloads"`
	// Npm holds npm package details (latest version manifest, dist-tags).
	Npm *npmDetail `json:"npm,omitempty"`
}

type pkgGroup struct {
	summary *packageSummary
	name    string
	arts    []*store.Artifact // newest version first
	latest  int               // index in arts of the latest stable version (0 if none is stable)
	updated time.Time
}

type packageSummary struct {
	count  int
	repos  map[int64]struct{}
	stable *store.Artifact
}

func (m *Module) packageGroups(ctx context.Context, eco store.Ecosystem, ids []int64, q string, summary bool) ([]*pkgGroup, error) {
	if !summary {
		arts, err := m.d.Store.ListFormatArtifacts(ctx, eco.Format, ids, q, "")
		if err != nil {
			return nil, err
		}
		return groupPackages(eco.ID, arts), nil
	}
	revision, err := m.d.Store.CatalogRevision(ctx)
	if err != nil {
		return nil, err
	}
	return m.catalog.get(ctx, eco.ID+":"+q, scopeKey(ids, revision), len(q) <= 256, func() ([]*pkgGroup, error) {
		return m.packageSummaries(ctx, eco, ids, q, 0, 0, nil)
	})
}

const catalogTTL = 3 * time.Second

type catalogReads struct {
	flight singleflight.Group
	last   atomic.Pointer[catalogSnapshot]
}

type catalogSnapshot struct {
	key     string
	expires time.Time
	groups  []*pkgGroup
}

func (c *catalogReads) get(ctx context.Context, ecosystem string, scope overviewKey, reuse bool, load func() ([]*pkgGroup, error)) ([]*pkgGroup, error) {
	key := fmt.Sprintf("%s:%x:%d", ecosystem, scope.scope, scope.revision)
	return sharedRead(ctx, &c.flight, key, func() ([]*pkgGroup, error) {
		if !reuse {
			return load()
		}
		if last := c.last.Load(); last != nil && last.key == key && time.Now().Before(last.expires) {
			return last.groups, nil
		}
		groups, err := load()
		if err == nil && len(groups) <= 2048 {
			links := 0
			for _, g := range groups {
				links += len(g.summary.repos)
			}
			if links <= 16384 {
				c.last.Store(&catalogSnapshot{key, time.Now().Add(catalogTTL), groups})
			}
		}
		return groups, err
	})
}

func (m *Module) packageSummaries(ctx context.Context, eco store.Ecosystem, ids []int64, q string, limit, offset int, names []string) ([]*pkgGroup, error) {
	byName := make(map[string]*pkgGroup)
	comparisons := make(map[[2]string]int)
	var groups []*pkgGroup
	visit := func(row store.Artifact) {
		a := &row
		g := byName[a.Name]
		if g == nil {
			g = &pkgGroup{name: a.Name, summary: &packageSummary{repos: make(map[int64]struct{})}}
			byName[a.Name] = g
			groups = append(groups, g)
		}
		g.summary.count++
		g.summary.repos[a.ProjectID] = struct{}{}
		if a.UpdatedAt.After(g.updated) {
			g.updated = a.UpdatedAt
		}
		newest := len(g.arts) == 0 || newerArtifact(eco.ID, packageVersion(a), packageVersion(g.arts[0]), comparisons)
		best := g.summary.stable
		if !newest && best != nil && (best == g.arts[0] || !newerArtifact(eco.ID, packageVersion(a), packageVersion(best), comparisons)) {
			return
		}
		next := *a
		if newest {
			g.arts = append(g.arts[:0], &next)
		}
		if stableVersion(eco.ID, a.Version) {
			g.summary.stable = &next
		}
	}
	var err error
	if names != nil {
		err = m.d.Store.VisitCatalogNames(ctx, eco.Format, ids, names, visit)
	} else if limit > 0 {
		err = m.d.Store.VisitCatalogPage(ctx, eco.Format, ids, limit, offset, visit)
	} else {
		err = m.d.Store.VisitPackageVersions(ctx, eco.Format, ids, q, visit)
	}

	for _, g := range groups {
		if best := g.summary.stable; best != nil && best != g.arts[0] {
			g.arts = append(g.arts, best)
			g.latest = 1
		}
	}
	return groups, err
}

func (g *pkgGroup) latestArt() *store.Artifact { return g.arts[g.latest] }

// groupPackages groups artifacts by name, versions sorted newest first,
// and picks each group's latest version: the newest stable one when any
// version is stable, else the newest (R11-4).
func groupPackages(eco string, arts []*store.Artifact) []*pkgGroup {
	comparisons := make(map[[2]string]int)
	by := map[string]*pkgGroup{}
	var out []*pkgGroup
	for _, a := range arts {
		g := by[a.Name]
		if g == nil {
			g = &pkgGroup{name: a.Name}
			by[a.Name] = g
			out = append(out, g)
		}
		g.arts = append(g.arts, a)
		if a.UpdatedAt.After(g.updated) {
			g.updated = a.UpdatedAt
		}
	}
	for _, g := range out {
		if eco == store.EcosystemPHP && len(g.arts) > 2 {
			keys := make(map[string]composer.SortKey, len(g.arts))
			for _, a := range g.arts {
				if _, ok := keys[a.Version]; !ok {
					keys[a.Version] = composer.VersionSortKey(a.Version)
				}
			}
			sort.SliceStable(g.arts, func(i, j int) bool {
				a, b := g.arts[i], g.arts[j]
				if c := keys[a.Version].Compare(keys[b.Version]); c != 0 {
					return c > 0
				}
				return newerUpload(packageVersion(a), packageVersion(b))
			})
		} else {
			sort.SliceStable(g.arts, func(i, j int) bool {
				return newerArtifact(eco, packageVersion(g.arts[i]), packageVersion(g.arts[j]), comparisons)
			})
		}
		for i, a := range g.arts {
			if stableVersion(eco, a.Version) {
				g.latest = i
				break
			}
		}
	}
	return out
}

// usageData is the usage information of a set of package names, already
// filtered by the caller's visibility (in SQL) and indexed by name.
type usageData struct {
	rows   map[string][]*store.PackageUsage // artifact and consumer (if any) readable
	images map[string][]*store.ImageUse     // image readable
}

func (m *Module) loadUsage(ctx context.Context, eco store.Ecosystem, names []string, set store.ProjectSet) (*usageData, error) {
	u := &usageData{rows: map[string][]*store.PackageUsage{}, images: map[string][]*store.ImageUse{}}
	if len(names) == 0 {
		return u, nil
	}
	rows, err := m.d.Store.ListPackageUsage(ctx, eco.Format, names, set)
	if err != nil {
		return nil, err
	}
	for _, row := range rows {
		u.rows[row.Name] = append(u.rows[row.Name], row)
	}
	loadImages := func() ([]*store.ImageUse, error) {
		return m.d.Store.ListImageUses(ctx, eco.ID, names, set)
	}
	var imgs []*store.ImageUse
	if len(names) == 1 {
		key := fmt.Sprintf("%s:%t:%x:%s", eco.ID, set == nil, scopeKey(set, 0).scope, names[0])
		imgs, err = sharedRead(ctx, &m.imageUses, key, loadImages)
	} else {
		imgs, err = loadImages()
	}
	if err != nil {
		return nil, err
	}
	for _, im := range imgs {
		u.images[im.Name] = append(u.images[im.Name], im)
	}
	return u, nil
}

// usedBy builds the used_by view of package name: consumer projects (with
// the versions they downloaded) and images (with the version they hold),
// with outdated flags against latest. When art is non-nil only that
// version's uses are included.
func (u *usageData) usedBy(eco, name, latest string, readable map[int64]*store.Project, art *store.Artifact) *usedByView {
	v := &usedByView{Projects: []*projectUse{}, Images: []*imageUse{}}
	byProject := map[int64]*projectUse{}
	versions := map[int64]map[string]bool{}
	for _, row := range u.rows[name] {
		if row.ConsumerProjectID == 0 || (art != nil && row.ArtifactID != art.ID) {
			continue
		}
		pu := byProject[row.ConsumerProjectID]
		if pu == nil {
			cp := readable[row.ConsumerProjectID]
			if cp == nil {
				continue // project created after the readable set was computed
			}
			pu = &projectUse{Name: cp.Name, Kind: cp.Kind}
			byProject[row.ConsumerProjectID] = pu
			versions[row.ConsumerProjectID] = map[string]bool{}
			v.Projects = append(v.Projects, pu)
		}
		if art == nil && !versions[row.ConsumerProjectID][row.Version] {
			versions[row.ConsumerProjectID][row.Version] = true
			pu.Versions = append(pu.Versions, &usedVersion{Version: row.Version,
				VersionNormalized: normalizeVersion(eco, row.Version), Outdated: outdated(eco, row.Version, latest)})
		}
	}
	sort.Slice(v.Projects, func(i, j int) bool { return v.Projects[i].Name < v.Projects[j].Name })
	for _, pu := range v.Projects {
		if art != nil {
			pu.Outdated = outdated(eco, art.Version, latest)
			continue
		}
		sort.SliceStable(pu.Versions, func(i, j int) bool { return compareVersions(eco, pu.Versions[i].Version, pu.Versions[j].Version) > 0 })
		pu.Outdated = len(pu.Versions) > 0 && pu.Versions[0].Outdated
	}
	for _, im := range u.images[name] {
		if art != nil && !sameVersion(eco, im.Version, art.Version) {
			continue
		}
		proj := readable[im.ProjectID]
		if proj == nil {
			continue
		}
		v.Images = append(v.Images, &imageUse{Project: proj.Name, Repository: im.Repository, Tags: im.Tags, Digest: im.Digest,
			ArtifactID: im.ImageID, Version: im.Version, VersionNormalized: normalizeVersion(eco, im.Version),
			Outdated: outdated(eco, im.Version, latest), InventoryTruncated: im.InventoryTruncated})
	}
	return v
}

func (m *Module) ecosystemParam(w http.ResponseWriter, r *http.Request) (store.Ecosystem, bool) {
	eco, ok := store.EcosystemByID(r.PathValue("id"))
	if !ok {
		notFound(w, "ecosystem")
	}
	return eco, ok
}

// buildItems renders the package items of groups (scan reports and the
// vulnerable flag in two queries for all of them).
func (m *Module) buildItems(ctx context.Context, eco store.Ecosystem, groups []*pkgGroup, u *usageData, readable map[int64]*store.Project) ([]*packageItem, error) {
	var ids, latestIDs []int64
	for _, g := range groups {
		latestIDs = append(latestIDs, g.latestArt().ID)
		for _, a := range g.arts {
			ids = append(ids, a.ID)
		}
	}
	scans, err := m.latestScans(ctx, ids)
	if err != nil {
		return nil, err
	}
	ok, err := m.d.Store.LatestSuccessfulScanReports(ctx, latestIDs)
	if err != nil {
		return nil, err
	}
	var fws map[int64][]string
	if eco.ID == store.EcosystemNode {
		if fws, err = m.d.Store.PackageFrameworks(ctx, latestIDs); err != nil {
			return nil, err
		}
	}
	view := func(a *store.Artifact) *versionView {
		return &versionView{Version: a.Version, VersionNormalized: normalizeVersion(eco.ID, a.Version), ArtifactID: a.ID,
			Project: readable[a.ProjectID].Name, PushedAt: a.CreatedAt, Size: a.Size, Scan: scans[a.ID]}
	}
	items := make([]*packageItem, 0, len(groups))
	for _, g := range groups {
		latest := g.latestArt()
		it := &packageItem{Name: g.name, VersionsCount: len(g.arts), Older: []*versionView{},
			Repositories: []string{},
			Vulnerable:   hasFindings(ok[latest.ID]), Frameworks: fws[latest.ID]}
		if u != nil {
			it.UsedBy = u.usedBy(eco.ID, g.name, latest.Version, readable, nil)
		}
		if g.summary != nil {
			it.VersionsCount = g.summary.count
			it.Latest = view(latest)
			if g.latest != 0 {
				it.LatestAny = view(g.arts[0])
			}
			for id := range g.summary.repos {
				it.Repositories = append(it.Repositories, readable[id].Name)
			}
			sort.Strings(it.Repositories)
			items = append(items, it)
			continue
		}
		repos := map[string]bool{}
		for i, a := range g.arts {
			vv := view(a)
			it.all = append(it.all, vv)
			switch {
			case i == g.latest:
				it.Latest = vv
			default:
				it.Older = append(it.Older, vv)
			}
			if n := readable[a.ProjectID].Name; !repos[n] {
				repos[n] = true
				it.Repositories = append(it.Repositories, n)
			}
		}
		if g.latest != 0 {
			it.LatestAny = it.all[0]
		}
		sort.Strings(it.Repositories)
		items = append(items, it)
	}
	return items, nil
}

func (m *Module) catalogScores(ctx context.Context, eco store.Ecosystem, ids []int64, set store.ProjectSet, names []string) (map[string]int, error) {
	load := func() (map[string]int, error) {
		scores, err := m.d.Store.PackageUsageScores(ctx, eco.Format, names, set)
		if err != nil {
			return nil, err
		}
		images, err := m.d.Store.ImageUseScores(ctx, eco.ID, names, set)
		if err != nil {
			return nil, err
		}
		for name, n := range images {
			scores[name] += n
		}
		return scores, nil
	}
	if names == nil {
		key := fmt.Sprintf("usage:%s:%t:%x", eco.ID, set == nil, scopeKey(ids, 0).scope)
		return sharedRead(ctx, &m.projectPages, key, load)
	}
	return load()

}

func (m *Module) usagePage(ctx context.Context, eco store.Ecosystem, ids []int64, set store.ProjectSet, offset, size int) ([]*pkgGroup, error) {
	names, err := m.d.Store.CatalogNames(ctx, eco.Format, ids)
	if err != nil || offset >= len(names) {
		return nil, err
	}
	return m.rankedPage(ctx, eco, ids, set, names, offset, size)
}

func (m *Module) rankedPage(ctx context.Context, eco store.Ecosystem, ids []int64, set store.ProjectSet, names []string, offset, size int) ([]*pkgGroup, error) {
	if len(names) == 1 {
		return m.packageSummaries(ctx, eco, ids, "", 0, 0, names)
	}
	score, err := m.catalogScores(ctx, eco, ids, set, nil)
	if err != nil {
		return nil, err
	}
	less := func(a, b string) bool {
		if score[a] != score[b] {
			return score[a] > score[b]
		}
		return a < b
	}
	sort.Slice(names, func(i, j int) bool { return less(names[i], names[j]) })
	names = names[offset:min(offset+size, len(names))]
	groups, err := m.packageSummaries(ctx, eco, ids, "", 0, 0, names)
	if err != nil {
		return nil, err
	}
	sort.Slice(groups, func(i, j int) bool { return less(groups[i].name, groups[j].name) })
	return groups, nil
}

type composerResult struct {
	groups            []*pkgGroup
	total, vulnerable int
}

func (m *Module) composerSummary(ctx context.Context, eco store.Ecosystem, ids []int64, set store.ProjectSet, v versionSummary, f store.ComposerFilter) (composerResult, error) {
	key := fmt.Sprintf("composer:%t:%x:%d:%#v", set == nil, scopeKey(ids, v.revision).scope, v.revision, f)
	return sharedRead(ctx, &m.projectPages, key, func() (composerResult, error) {
		page, err := m.d.Store.ComposerPageNames(ctx, ids, v.composerFindings, f)
		result := composerResult{total: page.Total, vulnerable: page.Vulnerable}
		if err != nil || len(page.Names) == 0 {
			return result, err
		}
		if f.ByUsage {
			if f.Offset >= page.Total {
				return result, nil
			}
			result.groups, err = m.rankedPage(ctx, eco, ids, set, page.Names, f.Offset, f.Limit)
			return result, err
		}
		groups, err := m.packageSummaries(ctx, eco, ids, "", 0, 0, page.Names)
		if err != nil {
			return result, err
		}
		rank := make(map[string]int, len(page.Names))
		for j, name := range page.Names {
			rank[name] = j
		}
		sort.Slice(groups, func(i, j int) bool { return rank[groups[i].name] < rank[groups[j].name] })
		result.groups = groups
		return result, nil
	})
}

// ---------- GET /api/v1/ecosystems/{id}/packages ----------

func (m *Module) listEcosystemPackages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	eco, ok := m.ecosystemParam(w, r)
	if !ok {
		return
	}
	sortBy := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("sort")))
	if sortBy == "" {
		sortBy = "name"
	}
	if sortBy != "name" && sortBy != "updated" && sortBy != "usage" {
		badRequest(w, "unknown sort (name, updated, usage)")
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := queryInt(r, "page", 1, 1, 1<<30)
	size := queryInt(r, "page_size", 50, 1, 200)

	readable, ids, set, err := m.readableProjects(ctx, principal(r))
	if err != nil {
		m.internal(w, r, err)
		return
	}
	onlyVulnerable := r.URL.Query().Get("vulnerable") == "1" || r.URL.Query().Get("vulnerable") == "true"
	summary := r.URL.Query().Get("summary") == "1"
	composerPage := eco.Format == store.FormatComposer && (sortBy == "updated" || q != "" || onlyVulnerable)
	if summary && (composerPage || (sortBy == "name" || sortBy == "usage") && q == "" && !onlyVulnerable) && eco.ID != store.EcosystemNode && r.URL.Query().Get("framework") == "" {
		totals, err := m.scopedOverview(ctx, ids, principal(r).ReadsAll())
		if err != nil {
			m.internal(w, r, err)
			return
		}
		for i, e := range store.Ecosystems {
			if e.ID != eco.ID {
				continue
			}
			v := totals[i]
			if composerPage {
				filter := store.ComposerFilter{Query: q, ByUsage: sortBy == "usage", Updated: sortBy == "updated", OnlyVulnerable: onlyVulnerable, Offset: (page - 1) * size, Limit: size}
				data, err := m.composerSummary(ctx, eco, ids, set, v, filter)
				if err != nil {
					m.internal(w, r, err)
					return
				}
				revision, err := m.d.Store.CatalogRevision(ctx)
				if err != nil {
					m.internal(w, r, err)
					return
				}
				if revision != v.revision {
					break
				}
				m.writePackagePage(w, r, eco, readable, set, data.groups, page, size, data.total, data.vulnerable, nil)
				return
			}
			key := fmt.Sprintf("%s:%s:%d:%d:%t", eco.ID, sortBy, page, size, set == nil)
			groups, err := m.catalogPage.get(ctx, key, scopeKey(ids, v.revision), sortBy == "name", func() ([]*pkgGroup, error) {
				if sortBy == "usage" {
					return m.usagePage(ctx, eco, ids, set, (page-1)*size, size)
				}
				groups, err := m.packageSummaries(ctx, eco, ids, "", size, (page-1)*size, nil)
				if err != nil {
					return nil, err
				}
				sort.Slice(groups, func(i, j int) bool { return groups[i].name < groups[j].name })
				return groups, nil
			})
			if err != nil {
				m.internal(w, r, err)
				return
			}
			revision, err := m.d.Store.CatalogRevision(ctx)
			if err != nil {
				m.internal(w, r, err)
				return
			}
			if revision != v.revision {
				break
			}
			m.writePackagePage(w, r, eco, readable, set, groups, page, size, int(v.packages), int(v.vulnerable), nil)
			return
		}
	}
	groups, err := m.packageGroups(ctx, eco, ids, q, summary)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	frameworkTotals, groups, err := m.filterFramework(ctx, eco, groups, r.URL.Query().Get("framework"))
	if err != nil {
		if isBadInput(err) {
			badRequest(w, err.Error())
			return
		}
		m.internal(w, r, err)
		return
	}

	// Vulnerable = the latest version's latest successful scan has findings
	// (same rule as packageItem.Vulnerable). Counted over ALL matching
	// packages, not just the page, and usable as a filter (?vulnerable=1).
	latestIDs := make([]int64, len(groups))
	for i, g := range groups {
		latestIDs[i] = g.latestArt().ID
	}
	okReports, err := m.d.Store.LatestSuccessfulScanReports(ctx, latestIDs)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	vulnerableTotal := 0

	kept := groups[:0:0]
	for _, g := range groups {
		v := hasFindings(okReports[g.latestArt().ID])
		if v {
			vulnerableTotal++
		}
		if !onlyVulnerable || v {
			kept = append(kept, g)
		}
	}
	groups = kept

	switch sortBy {
	case "name":
		sort.Slice(groups, func(i, j int) bool { return groups[i].name < groups[j].name })
	case "updated":
		sort.SliceStable(groups, func(i, j int) bool {
			if !groups[i].updated.Equal(groups[j].updated) {
				return groups[i].updated.After(groups[j].updated)
			}
			return groups[i].name < groups[j].name
		})
	case "usage":
		// Usage score = distinct consumer projects + distinct images,
		// counted in SQL over the rows the caller may see (R11-2). Without
		// a search every name of the ecosystem is scored in one query per
		// source; the visibility filter keeps it to readable projects.
		var names []string
		if q != "" {
			names = make([]string, len(groups))
			for i, g := range groups {
				names[i] = g.name
			}
		}
		score := map[string]int{}
		if len(groups) > 0 {
			score, err = m.catalogScores(ctx, eco, ids, set, names)
			if err != nil {
				m.internal(w, r, err)
				return
			}
		}
		sort.SliceStable(groups, func(i, j int) bool {
			if a, b := score[groups[i].name], score[groups[j].name]; a != b {
				return a > b
			}
			return groups[i].name < groups[j].name
		})
	}
	total := len(groups)
	start := (page - 1) * size
	if start > total {
		start = total
	}
	end := start + size
	if end > total {
		end = total
	}
	pageGroups := groups[start:end]
	m.writePackagePage(w, r, eco, readable, set, pageGroups, page, size, total, vulnerableTotal, frameworkTotals)
}

func (m *Module) writePackagePage(w http.ResponseWriter, r *http.Request, eco store.Ecosystem, readable map[int64]*store.Project, set store.ProjectSet, pageGroups []*pkgGroup, page, size, total, vulnerableTotal int, frameworkTotals map[string]int64) {
	ctx := r.Context()
	var usage *usageData
	if r.URL.Query().Get("summary") != "1" || r.URL.Query().Get("usage") != "0" {
		names := make([]string, len(pageGroups))
		for i, g := range pageGroups {
			names[i] = g.name
		}
		var err error
		usage, err = m.loadUsage(ctx, eco, names, set)
		if err != nil {
			m.internal(w, r, err)
			return
		}
	}
	items, err := m.buildItems(ctx, eco, pageGroups, usage, readable)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	res := map[string]any{"items": items, "page": page, "page_size": size, "total": total,
		"vulnerable_total": vulnerableTotal}
	if frameworkTotals != nil {
		res["frameworks_total"] = frameworkTotals
	}
	app.WriteList(w, r, res)
}

// ---------- GET /api/v1/ecosystems/{id}/packages/{name...} ----------

const maxRecentDownloads = 50

// hiddenPrincipal replaces principal names the caller may not see.
const hiddenPrincipal = "—"

func (m *Module) getEcosystemPackage(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	eco, ok := m.ecosystemParam(w, r)
	if !ok {
		return
	}
	name := normalizePackageName(eco.ID, strings.Trim(r.PathValue("name"), "/"))
	p := principal(r)
	readable, ids, set, err := m.readableProjects(ctx, p)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	load := func() ([]*pkgGroup, error) {
		arts, err := m.d.Store.ListFormatArtifacts(ctx, eco.Format, ids, "", name)
		if err != nil {
			return nil, err
		}
		return groupPackages(eco.ID, arts), nil
	}
	var groups []*pkgGroup
	if eco.ID == store.EcosystemPHP && name != "" {
		revision, e := m.d.Store.CatalogRevision(ctx)
		if e != nil {
			m.internal(w, r, e)
			return
		}
		key := fmt.Sprintf("%d:%x:%s", revision, scopeKey(ids, revision).scope, name)
		groups, err = sharedRead(ctx, &m.composerDetails, key, load)
	} else if name != "" {
		groups, err = load()
	}
	if err != nil {
		m.internal(w, r, err)
		return
	}
	if len(groups) == 0 {
		if !p.Authenticated() {
			deny(w, r)
			return
		}
		notFound(w, "package")
		return
	}
	usage, err := m.loadUsage(ctx, eco, []string{name}, set)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	items, err := m.buildItems(ctx, eco, groups, usage, readable)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	it := &packageDetail{packageItem: items[0]}
	g := groups[0]
	latest := g.latestArt().Version
	consumers := make(map[int64][]*store.PackageUsage)
	for _, row := range usage.rows[name] {
		consumers[row.ArtifactID] = append(consumers[row.ArtifactID], row)
	}
	versionKey := func(version, normalized string) string {
		if normalized != "" {
			return normalized
		}
		return ":" + version
	}
	images := make(map[string][]*store.ImageUse)
	for _, im := range usage.images[name] {
		key := versionKey(im.Version, normalizeVersion(eco.ID, im.Version))
		images[key] = append(images[key], im)
	}
	perVersion := usageData{rows: map[string][]*store.PackageUsage{}, images: map[string][]*store.ImageUse{}}
	it.Versions = make([]*versionDetail, len(it.all))
	for i, v := range it.all {
		perVersion.rows[name] = consumers[v.ArtifactID]
		perVersion.images[name] = images[versionKey(v.Version, v.VersionNormalized)]
		it.Versions[i] = &versionDetail{versionView: *v, UsedBy: perVersion.usedBy(eco.ID, name, latest, readable, g.arts[i])}
	}
	it.RecentDownloads, err = m.recentDownloads(ctx, eco, name, p, readable, set)
	if err != nil {
		m.internal(w, r, err)
		return
	}
	if eco.ID == store.EcosystemNode {
		if it.Npm, err = m.npmPackageDetail(ctx, g, readable); err != nil {
			m.internal(w, r, err)
			return
		}
	}
	app.WriteJSON(w, http.StatusOK, it)
}

// recentDownloads lists the newest downloads of a package (R11-1). Rows of
// versions or consumer projects the caller cannot read are never included.
// A principal's name is shown only to administrators, to the principal
// itself and, for project robots, to readers of the robot's (consumer)
// project; other principals are folded into anonymized rows ("—", one per
// version and principal kind). Anonymous callers get no downloads at all.
func (m *Module) recentDownloads(ctx context.Context, eco store.Ecosystem, name string, p *auth.Principal, readable map[int64]*store.Project, set store.ProjectSet) ([]*downloadView, error) {
	out := []*downloadView{}
	if !p.Authenticated() {
		return out, nil
	}
	viewer := store.DownloadViewer{All: p.ReadsAll(), Name: p.Name, Kind: store.PrincipalUser}
	if p.Kind == auth.KindRobot {
		viewer.Kind = store.PrincipalRobot
	}
	rows, err := m.d.Store.RecentDownloads(ctx, eco.Format, name, set, viewer, maxRecentDownloads)
	if err != nil {
		return nil, err
	}
	for _, d := range rows {
		dv := &downloadView{Principal: d.Principal, PrincipalKind: d.PrincipalKind, Version: d.Version, LastSeen: d.LastSeen, Downloads: d.Downloads}
		if d.Principal == "" {
			dv.Principal, dv.Aggregated = hiddenPrincipal, true
		}
		if d.ConsumerProjectID != 0 {
			cp := readable[d.ConsumerProjectID]
			if cp == nil {
				continue
			}
			n := cp.Name
			dv.Project = &n
		}
		out = append(out, dv)
	}
	return out, nil
}
