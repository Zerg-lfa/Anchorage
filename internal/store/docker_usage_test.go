package store

import (
	"testing"
	"time"
)

func TestDockerQuotaSharedLayersAndUploads(t *testing.T) {
	ctx := t.Context()
	s, err := testDBOpener(t)()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, q := &Project{Name: "quota"}, &Project{Name: "other"}
	for _, pr := range []*Project{p, q} {
		if err := s.CreateProject(ctx, pr); err != nil {
			t.Fatal(err)
		}
	}
	for _, link := range []struct {
		id   int64
		repo string
		size int64
	}{{p.ID, "a", 11}, {p.ID, "b", 11}, {q.ID, "c", 13}} {
		if err := s.LinkDockerBlob(ctx, link.id, link.repo, "shared", link.size); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range []*Artifact{
		{ProjectID: p.ID, Format: FormatDocker, Name: "a", Version: "v1", Digest: "m1", Metadata: []byte(`{"manifest_size":3,"layers":[{"digest":"shared","size":20},{"digest":"local","size":7},{"digest":"external","size":50,"urls":["url"]}]}`)},
		{ProjectID: p.ID, Format: FormatDocker, Name: "b", Version: "v2", Digest: "m2", Metadata: []byte(`{"manifest_size":4,"layers":[{"digest":"local","size":7}]}`)},
		{ProjectID: p.ID, Format: FormatPyPI, Name: "package", Version: "1", Digest: "pkg", Size: 9},
	} {
		if err := s.UpsertArtifact(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"active", "excluded"} {
		if err := s.CreateDockerUpload(ctx, &DockerUpload{UUID: id, ProjectID: p.ID, Repository: "a", Size: 5}); err != nil {
			t.Fatal(err)
		}
	}
	since := time.Now().Add(-time.Hour)
	if got, err := s.DockerProjectUsage(ctx, p.ID, since, "excluded"); err != nil || got != 32 {
		t.Fatalf("docker usage %d, %v", got, err)
	}
	if got, err := s.ProjectQuotaUsage(ctx, p.ID, since, ""); err != nil || got != 46 {
		t.Fatalf("project usage %d, %v", got, err)
	}
	if got, err := s.ProjectQuotaUsage(ctx, p.ID, time.Now().Add(time.Hour), ""); err != nil || got != 36 {
		t.Fatalf("without uploads %d, %v", got, err)
	}
}
