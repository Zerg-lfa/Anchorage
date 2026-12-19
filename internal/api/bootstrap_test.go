package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"anchorage/internal/auth"
)

func TestBootstrapMatchesIndividualReads(t *testing.T) {
	e := newEnv(t)
	e.expect(anon, "GET", "/api/v1/bootstrap", nil, 401)
	group := e.createGroup("team")
	e.createGroup("empty")
	e.expect(admin, "POST", "/api/v1/projects", map[string]any{"name": "hidden", "group_id": group.ID}, 201)
	e.expect(admin, "POST", "/api/v1/projects", map[string]any{"name": "visible", "public": true, "group_id": group.ID}, 201)
	e.expect(alice, "POST", "/api/v1/projects", map[string]any{"name": "internal", "internal": true}, 201)
	var robot secretResponse
	if code := e.do(admin, "POST", "/api/v1/robots", map[string]any{"name": "ci", "permissions": []map[string]any{{"project": "hidden", "actions": []string{"read", "pull"}}}}, &robot); code != 201 {
		t.Fatal(code)
	}
	if code := e.do(cred{robot.Name, robot.Secret}, "GET", "/api/v1/bootstrap", nil, nil); code != 403 {
		t.Fatalf("robot status %d", code)
	}
	manager := cred{"manager", "Passw0rd1"}
	e.expect(admin, "POST", "/api/v1/roles", map[string]any{"scope": "system", "name": "groupmanager", "title": "Group manager", "permissions": []string{"groups"}}, 201)
	e.createUser(admin, map[string]any{"username": manager.user, "password": manager.pass, "system_role": "custom:groupmanager"}, 201)
	for _, who := range []cred{admin, alice, bob, manager} {
		var got map[string]any
		if code := e.do(who, "GET", "/api/v1/bootstrap", nil, &got); code != 200 || len(got) != 4 {
			t.Fatalf("%s bootstrap %d", who.user, code)
		}
		for _, key := range []string{"me", "projects", "groups", "systeminfo"} {
			var want any
			if code := e.do(who, "GET", "/api/v1/"+key, nil, &want); code != 200 || !reflect.DeepEqual(got[key], want) {
				t.Errorf("%s %s differs, status %d", who.user, key, code)
			}
		}
	}
}

func TestBootstrapCookieRevocation(t *testing.T) {
	e := newEnv(t)
	u, err := e.d.Store.GetUserByName(t.Context(), alice.user)
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := e.d.Auth.NewSession(t.Context(), u, "password", "")
	if err != nil {
		t.Fatal(err)
	}
	read := func(status int) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), "GET", e.srv.URL+"/api/v1/bootstrap", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.AddCookie(&http.Cookie{Name: auth.SessionCookieName, Value: tok})
		req.Header.Set("X-Requested-With", "XMLHttpRequest")
		res, err := e.srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != status || res.Header.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("status %d cache %q", res.StatusCode, res.Header.Get("Cache-Control"))
		}
		var data struct {
			Me struct {
				Name    string
				Session bool
			}
		}
		if err := json.NewDecoder(res.Body).Decode(&data); err != nil {
			t.Fatal(err)
		}
		if status == 200 && (data.Me.Name != alice.user || !data.Me.Session) || status != 200 && data.Me.Name != "" {
			t.Fatal("unexpected session")
		}
	}
	read(200)
	if err := e.d.Auth.EndSession(t.Context(), tok); err != nil {
		t.Fatal(err)
	}
	read(401)
}
