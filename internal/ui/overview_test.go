package ui

import (
	"encoding/json"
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
