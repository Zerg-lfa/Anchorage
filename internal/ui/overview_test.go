package ui

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"anchorage/internal/api"
)

func TestRenderedOverview(t *testing.T) {
	var data api.Bootstrap
	if err := json.Unmarshal([]byte(`{"me":{"session":true,"language":"en"},"systeminfo":{"ui_language":"ru"},"projects":[
 {"name":"repo","kind":"packages"},
 {"name":"private","counts":{"images":0}},
 {"name":"example","description":"</a><script>alert(1)</script>","group_id":1,"group_name":"<team>","usage_bytes":1024,"effective_quota_bytes":2048,"public":true,"counts":{"images":2,"by_format":{"docker":2}},"current_user_role":"guest"}
 ]}`), &data); err != nil {
		t.Fatal(err)
	}
	html := string(renderOverview(&data))
	for _, part := range []string{`href="#/projects/example"`, "2 images", "1.0 KiB of 2.0 KiB", "0 images", "Guest", "&lt;team&gt;", "&lt;/a&gt;&lt;script&gt;", "vis-public", "vis-private"} {
		if !strings.Contains(html, part) {
			t.Errorf("missing %q", part)
		}
	}
	if strings.Contains(html, "<script>") || strings.Contains(html, "#/projects/repo") || strings.Count(html, `class="stats"`) != 2 || strings.Index(html, "#/projects/example") > strings.Index(html, "#/projects/private") {
		t.Fatal("unexpected markup or order")
	}
	data.Me["language"] = ""
	if !strings.Contains(string(renderOverview(&data)), "2 образа") {
		t.Error("wrong default locale")
	}
	data.SystemInfo["limited"] = true
	if renderOverview(&data) != nil {
		t.Error("limited overview")
	}
	data.SystemInfo["limited"] = false
	data.Me["session"] = false
	if renderOverview(&data) != nil {
		t.Error("overview without session")
	}
}

func TestOverviewImageCounts(t *testing.T) {
	for n, want := range map[int64]string{1: "1 образ", 4: "4 образа", 11: "11 образов", 12: "12 образов", 21: "21 образ", 115: "115 образов"} {
		if got := imageCount(n, false); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}

func TestOverviewStreamIsolation(t *testing.T) {
	m := New(nil)
	for _, name := range []string{"first-project", "second-project"} {
		data := &api.Bootstrap{Me: map[string]any{"session": true, "name": name, "padding": strings.Repeat("x", 70000)}}
		m.bootstrap = func(*http.Request) (*api.Bootstrap, error) { return data, nil }
		req := httptest.NewRequest("GET", "/ui/", nil)
		plain := httptest.NewRecorder()
		m.streamIndex(plain, req)
		req.Header.Set("Accept-Encoding", "gzip")
		zip := httptest.NewRecorder()
		m.streamIndex(zip, req)
		links := zip.Result().Header.Values("Link")
		if len(links) != 2 || !zip.Flushed {
			t.Fatalf("missing preload headers: %v", links)
		}
		for i, script := range []string{"i18n.js", "app.js"} {
			url := "/ui/static/" + script + "?v=" + m.b.version
			if links[i] != "<"+url+">; rel=preload; as=script" || !bytes.Contains(m.b.sessionHead, []byte(url)) {
				t.Fatalf("invalid preload for %s", url)
			}
		}
		reader, err := gzip.NewReader(zip.Body)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatal(err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(body, plain.Body.Bytes()) || !bytes.Contains(body, []byte(name)) || bytes.Count(body, []byte("session-data\">")) != 1 {
			t.Fatal("wrong session payload")
		}
	}
}

func TestOverviewPreviewLimit(t *testing.T) {
	var data api.Bootstrap
	projects := make([]string, 60)
	for i := range projects {
		projects[i] = fmt.Sprintf(`{"name":"p%02d","group_id":%d,"group_name":"g%d"}`, i, i/30+1, i/30)
	}
	if err := json.Unmarshal([]byte(`{"me":{"session":true},"projects":[`+strings.Join(projects, ",")+`]}`), &data); err != nil {
		t.Fatal(err)
	}
	html := string(renderOverview(&data))
	if strings.Count(html, `class="grid"`) != 4 || strings.Count(html, `class="stats"`) != 16 || strings.Count(html, "data-summary") != 44 {
		t.Fatal("unexpected preview size")
	}
	for i := range projects {
		if strings.Count(html, fmt.Sprintf(`href="#/projects/p%02d"`, i)) != 1 {
			t.Fatalf("project %d missing or duplicated", i)
		}
	}
}

func TestSummaryLinks(t *testing.T) {
	if got := summaryLinks([]string{"sample.project-2"}); got != `<a class="card" data-summary href="#/projects/sample.project-2">sample.project-2</a>` {
		t.Fatal(got)
	}
	for _, name := range []string{"", "a&b", "a/b", "a?<x>", `a" onclick="x`, "a#b", "a%00"} {
		if summaryLinks([]string{"safe", name}) != "" {
			t.Fatal(name)
		}
	}
}

func TestSessionHeadBeforeBootstrap(t *testing.T) {
	m := New(nil)
	for _, enc := range []string{"", "gzip"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Accept-Encoding", enc)
		m.bootstrap = func(*http.Request) (*api.Bootstrap, error) {
			if !w.Flushed || w.Body.Len() == 0 {
				t.Fatal("session head blocked on bootstrap")
			}
			return nil, context.Canceled
		}
		m.streamIndex(w, req)
	}
}
