package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"anchorage/internal/app"
	"anchorage/internal/auth"
	"anchorage/internal/config"
	"anchorage/internal/store"
)

func TestBatchedReadQueries(t *testing.T) {
	db, q, err := store.OpenCounting()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	p := &store.Project{Name: "public", Public: true}
	if err := db.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	mod := New(&app.Deps{Store: db, Auth: auth.New(db), Config: config.Default()})
	for i := range 32 {
		if err := db.CreateProject(ctx, &store.Project{Name: fmt.Sprintf("priv-%d", i)}); err != nil {
			t.Fatal(err)
		}
		digest := fmt.Sprintf("sha256:%064d", i)
		a := store.Artifact{Format: store.FormatDocker, ProjectID: p.ID, Name: "test", Version: digest, Digest: digest, PushedBy: "admin"}
		if err := db.UpsertArtifact(ctx, &a); err != nil {
			t.Fatal(err)
		}
	}
	for _, rb := range []*store.Robot{{Name: "sys"}, {Name: "agent", ProjectID: &p.ID}} {
		if err := db.CreateRobot(ctx, rb); err != nil {
			t.Fatal(err)
		}
	}
	admin := &auth.Principal{Kind: auth.KindUser, IsAdmin: true}
	user := &auth.Principal{Kind: auth.KindUser, User: &store.User{ID: 1}}
	check := func(path string, who *auth.Principal, handler http.HandlerFunc, limit int64) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, who), "GET", path, nil)
		r.SetPathValue("name", p.Name)
		w := httptest.NewRecorder()
		q.Reset()
		handler(w, r)
		t.Log(path, w.Code, q.Queries())
		if w.Code != 200 || q.Queries() > limit {
			t.Fatalf("%s status %d queries %d", path, w.Code, q.Queries())
		}
		return w
	}
	check("/?q=test", user, mod.search, 8)
	check("/?category=images&repository=test", admin, mod.listArtifacts, 6)
	check("/?type=images", user, mod.vulnReportSummary, 6)
	w := check("/?scope=all", admin, mod.listSystemRobots, 3)
	var got []robotResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || len(got) != 2 || got[0].Name != "sys" || got[1].Name != "agent" || got[1].Project != p.Name {
		t.Fatalf("robots %+v %v", got, err)
	}
}

func TestBatchedAccessParity(t *testing.T) {
	e, _ := ecoFixture(t)
	ctx := t.Context()
	m := New(e.d)
	projects, err := e.d.Store.ListProjects(ctx)
	if err != nil {
		t.Fatal(err)
	}
	own, err := e.d.Store.GetProjectByName(ctx, "svca")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []*auth.Principal{
		{Kind: auth.KindAnonymous},
		{Kind: auth.KindAnonymous, TrustedPull: true},
		{Kind: auth.KindUser, User: &store.User{ID: e.userID(alice.user)}, IsAdmin: true},
		{Kind: auth.KindUser, User: &store.User{ID: e.userID(alice.user)}},
		{Kind: auth.KindUser, User: &store.User{ID: e.userID(bob.user)}},
		{Kind: auth.KindRobot, Robot: &store.Robot{ProjectID: &own.ID, Permissions: []store.RobotPermission{{Project: own.Name, Actions: []string{"pull"}}}}},
		{Kind: auth.KindRobot, Robot: &store.Robot{ProjectID: &own.ID, Permissions: []store.RobotPermission{{Project: own.Name, Actions: []string{"push"}}}}},
		{Kind: auth.KindRobot, Robot: &store.Robot{Permissions: []store.RobotPermission{{Project: "*", Actions: []string{"read"}}}}},
	} {
		readable, _, _, err := m.readableProjects(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		for _, proj := range projects {
			want := m.visible(ctx, p, proj) && e.d.Auth.Can(ctx, p, proj, auth.ActionRead)
			if (readable[proj.ID] != nil) != want {
				t.Fatalf("%v %s want read=%t", p.Kind, proj.Name, want)
			}
		}
	}
}

func TestConcurrentProjectPagesDuringWrites(t *testing.T) {
	db, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := t.Context()
	mod := New(&app.Deps{Store: db, Auth: auth.New(db), Config: config.Default()})
	p := &store.Project{Name: "private"}
	if err := db.CreateProject(ctx, p); err != nil {
		t.Fatal(err)
	}
	write := func(i int) error {
		digest := fmt.Sprintf("sha256:%064x", i)
		a := &store.Artifact{Format: store.FormatDocker, ProjectID: p.ID, Name: fmt.Sprintf("repo%d", i%2), Version: digest, Digest: digest}
		return db.UpsertArtifact(ctx, a)
	}
	for i := range 4 {
		if err := write(i); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	done := make(chan struct{}, 11)
	for i := range 10 {
		go func() {
			defer func() { done <- struct{}{} }()
			<-start
			who := &auth.Principal{Kind: auth.KindUser, IsAdmin: true}
			if i == 9 {
				who = &auth.Principal{Kind: auth.KindAnonymous}
			}
			for j := range 6 {
				name := fmt.Sprintf("repo%d", (i+j)%2)
				for _, h := range []http.HandlerFunc{mod.listArtifacts, mod.listRepositories} {
					r := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, who), "GET", "/?q="+name, nil)
					r.SetPathValue("name", p.Name)
					w := httptest.NewRecorder()
					h(w, r)
					if i == 9 {
						if w.Code != 401 && w.Code != 403 && w.Code != 404 {
							t.Errorf("anonymous status %d", w.Code)
						}
						continue
					}
					var page struct{ Items []struct{ Name string } }
					if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &page) != nil || len(page.Items) == 0 {
						t.Errorf("response %d for %s", w.Code, name)
						return
					}
					for _, item := range page.Items {
						if item.Name != name {
							t.Errorf("crossed filter %s / %s", name, item.Name)
						}
					}
				}
			}
		}()
	}
	go func() {
		defer func() { done <- struct{}{} }()
		<-start
		for i := 4; i < 32; i++ {
			if err := write(i); err != nil {
				t.Error(err)
				return
			}
		}
	}()
	close(start)
	for range 11 {
		<-done
	}
	total, err := db.CountArtifactsFiltered(ctx, store.ArtifactFilter{ProjectID: p.ID})
	if err != nil || total != 32 {
		t.Fatalf("artifacts %d: %v", total, err)
	}
}

func TestImageListMetadata(t *testing.T) {
	raw := json.RawMessage(`{"layers":[{"digest":"sha256:1"}],"manifests":[{"digest":"sha256:2"}],"architecture":"arm64","tags":["v1"]}`)
	if got := string(imageListMetadata(raw)); got != `{"architecture":"arm64","manifests":[{"digest":"sha256:2"}],"tags":["v1"]}` {
		t.Fatal(got)
	}
	for _, value := range []string{"{}", "null", `{"os":"linux"}`} {
		if got := string(imageListMetadata(json.RawMessage(value))); got != value {
			t.Fatal(got)
		}
	}
}
