package pkgutil

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"anchorage/internal/app"
	"anchorage/internal/packages/pkgutil/pkgtest"
	"anchorage/internal/storage"
	"anchorage/internal/store"
)

type competingUpload struct {
	storage.Driver
	beforePut func() error
}

func (b competingUpload) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if err := b.beforePut(); err != nil {
		return err
	}
	return b.Driver.Put(ctx, key, r, size)
}

func TestPublishNpmOtherReplicaWins(t *testing.T) {
	ctx := t.Context()
	e := pkgtest.New(t, func(*app.Deps, *http.ServeMux) {})
	makePub := func(body string) Publication {
		sp, err := SpoolBytes([]byte(body))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(sp.Close)
		return Publication{Project: e.Private, Format: store.FormatNpm, Name: "app", Version: "1.0.0", Immutable: true, Files: []File{{Name: "app-1.0.0.tgz", Spool: sp}}}
	}
	winner, loser := makePub("winner"), makePub("loser")
	e.Deps.Blobs = competingUpload{Driver: e.Blobs, beforePut: func() error {
		e.Deps.Blobs = e.Blobs
		_, err := publishLocked(ctx, e.Deps, winner, winner.Name, winner.Version)
		return err
	}}
	if _, err := Publish(ctx, e.Deps, loser); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected conflict, got %v", err)
	}
	a, err := e.Store.FindArtifact(ctx, e.Private.ID, winner.Format, winner.Name, winner.Version)
	if err != nil {
		t.Fatal(err)
	}
	files, err := e.Store.ListArtifactFiles(ctx, a.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("files %v, error %v", files, err)
	}
	r, err := e.Blobs.Get(ctx, files[0].BlobKey)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	body, err := io.ReadAll(r)
	if err != nil || string(body) != "winner" {
		t.Fatalf("winner content %q, error %v", body, err)
	}
}
