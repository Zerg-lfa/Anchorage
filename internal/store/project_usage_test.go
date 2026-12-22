package store

import (
	"context"
	"testing"
)

func TestBatchUsageAndCountsMatchPerProject(t *testing.T) {
	ctx := context.Background()
	open := testDBOpener(t)
	s, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	mk := func(name string) *Project {
		p := &Project{Name: name}
		if err := s.CreateProject(ctx, p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pkg := func(p *Project, format, name, ver string, size int64) {
		a := &Artifact{ProjectID: p.ID, Format: format, Name: name, Version: ver, Size: size}
		if format == FormatDocker {
			a.Digest = ver
		}
		if err := s.UpsertArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	image := func(p *Project, name, digest, meta string) {
		a := &Artifact{ProjectID: p.ID, Format: FormatDocker, Name: name, Version: digest, Digest: digest, Metadata: []byte(meta)}
		if err := s.UpsertArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	// Project A: packages of several formats + a multi-arch docker image with
	// shared and distinct layers, a blob link and a recent upload.
	a := mk("alpha")
	pkg(a, FormatPyPI, "requests", "2.31.0", 1000)
	pkg(a, FormatPyPI, "requests", "2.30.0", 900)
	pkg(a, FormatNpm, "left-pad", "1.3.0", 50)
	img := `{"config":"sha256:ca","config_media_type":"` + MediaTypeOCIImageConfig +
		`","manifest_size":10,"layers":[{"digest":"sha256:L1","size":500},{"digest":"sha256:L2","size":300}]}`
	armImg := `{"config":"sha256:ca","config_media_type":"` + MediaTypeOCIImageConfig +
		`","manifest_size":10,"layers":[{"digest":"sha256:L1","size":500},{"digest":"sha256:L3","size":200}]}`
	image(a, "app", "sha256:amd", img)
	image(a, "app", "sha256:arm", armImg)
	if err := s.LinkDockerBlob(ctx, a.ID, "app", "sha256:L1", 500); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDockerUpload(ctx, &DockerUpload{UUID: "u-a", ProjectID: a.ID, Repository: "app", Size: 42}); err != nil {
		t.Fatal(err)
	}

	// Project B: packages only.
	b := mk("beta")
	pkg(b, FormatComposer, "monolog/monolog", "3.5.0", 2048)
	pkg(b, FormatGo, "example.com/mod", "v1.2.3", 777)
	pkg(b, FormatPyPI, "requests", "2.31.0", 11)
	pkg(b, FormatPyPI, "second", "2.31.0", 17)
	image(a, "another", "sha256:third", img)
	image(a, "foreign", "sha256:foreign", `{"manifest_size":17,"layers":[{"digest":"sha256:external","size":8000,"urls":["https://example.org"]}]}`)
	image(a, "empty", "sha256:empty", `{"manifest_size":15,"layers":null}`)

	// Project C: empty.
	c := mk("gamma")

	ids, err := s.AllProjectIDs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	found := map[int64]bool{}
	for _, id := range ids {
		found[id] = true
	}
	if len(ids) != 3 || !found[a.ID] || !found[b.ID] || !found[c.ID] {
		t.Fatalf("project ids: %v", ids)
	}
	usage, counts, err := s.ProjectUsageAndCounts(ctx)
	if err != nil {
		t.Fatal(err)
	}

	for _, p := range []*Project{a, b, c} {
		want, err := s.QuotaUsage(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if usage[p.ID] != want {
			t.Errorf("%s: batch usage %d, per-project %d", p.Name, usage[p.ID], want)
		}
		wc, err := s.CountArtifacts(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		gc := counts[p.ID]
		if gc == nil {
			gc = ZeroArtifactCounts()
		}
		if gc.Images != wc.Images || gc.Packages != wc.Packages || gc.Repositories != wc.Repositories {
			t.Errorf("%s: batch counts %+v, per-project %+v", p.Name, gc, wc)
		}
		for _, f := range []string{FormatDocker, FormatPyPI, FormatComposer, FormatGo, FormatNpm} {
			if gc.ByFormat[f] != wc.ByFormat[f] {
				t.Errorf("%s: format %s batch %d per-project %d", p.Name, f, gc.ByFormat[f], wc.ByFormat[f])
			}
		}
	}
	// Sanity: project A actually has non-trivial usage (not a vacuous match).
	if usage[a.ID] == 0 {
		t.Fatal("alpha usage is 0; test did not seed usage")
	}
}

func TestRefreshProjectTotals(t *testing.T) {
	ctx := context.Background()
	s, err := testDBOpener(t)()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p := &Project{Name: "refresh"}
	if err := s.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	first, _, snap, err := s.RefreshProjectTotals(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.LinkDockerBlob(ctx, p.ID, "app", "sha256:abc", 123); err != nil {
		t.Fatal(err)
	}
	second, _, same, err := s.RefreshProjectTotals(ctx, snap)
	if err != nil || first[p.ID] != 0 || second[p.ID] != 123 || (s.dialect == dialectPostgres && (snap == nil || same != snap)) {
		t.Fatalf("blob refresh %v %v %v", first, second, err)
	}
	if err := s.UpsertArtifact(ctx, &Artifact{ProjectID: p.ID, Format: FormatPyPI, Name: "test", Version: "1.0", Size: 10}); err != nil {
		t.Fatal(err)
	}
	third, counts, _, err := s.RefreshProjectTotals(ctx, same)
	if err != nil || third[p.ID] != 133 || second[p.ID] != 123 || counts[p.ID] == nil || counts[p.ID].Packages != 1 {
		t.Fatalf("artifact refresh %v %v", third, err)
	}
}
