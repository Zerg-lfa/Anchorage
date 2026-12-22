package ui

import (
	"bytes"
	"fmt"
	"html/template"
	"sort"
	"strconv"
	"strings"

	"anchorage/internal/api"
	"anchorage/internal/store"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
)

type serviceCard struct {
	Name, Description, Scope, Visibility, Hint, Role, Usage, Count string
	Docker                                                         int64
}

type serviceBlock struct {
	Name    string
	indices []int
	Pages   []servicePage
}

type servicePage struct {
	Cards     []serviceCard
	More      []string
	Summaries template.HTML
}

var overviewTemplate = template.Must(template.New("overview").Parse(`
<div class="early-overview" data-rendered lang="{{.Lang}}">
<div class="page-head"><div class="titles"><h1>{{.Title}}</h1><p class="sub">{{.Subtitle}}</p></div></div>
<section class="ov-section st-section"><div class="section-head"><h2>{{.Stats}}</h2></div>{{template "bars"}}</section>
<section class="ov-section"><div class="section-head"><h2>{{.Integrations}}</h2></div><span class="sk-bar"></span></section>
<div class="stat-row">{{range 4}}<div class="stat">{{template "bars"}}</div>{{end}}</div>
<section class="ov-section"><div class="section-head"><h2>{{.Services}}</h2></div>
{{range .Blocks}}<div class="group-block">{{if .Name}}<div class="group-head"><h3>{{.Name}}</h3></div>{{end}}
<div class="grid-stack">{{range .Pages}}<div class="grid">{{range .Cards}}<a class="card" href="#/projects/{{.Name}}"><div class="card-title"><span class="name">{{.Name}}</span><span class="badge vis-{{.Scope}}" title="{{.Hint}}">{{.Visibility}}</span></div>{{if .Description}}<p class="desc">{{.Description}}</p>{{end}}<div class="chips">{{if .Docker}}<span class="chip fmt-docker" title="Docker: {{.Docker}}">Docker<span class="n">{{.Docker}}</span></span>{{else}}<span class="small muted">{{$.Empty}}</span>{{end}}</div><div class="stats"><span>{{.Count}}</span><span>{{.Usage}}</span>{{if .Role}}<span>{{.Role}}</span>{{end}}</div></a>{{end}}{{.Summaries}}{{range .More}}<a class="card" data-summary href="#/projects/{{.}}">{{.}}</a>{{end}}</div>{{end}}</div></div>{{end}}
</section></div>
{{define "bars"}}<div class="skeleton"><span class="sk-bar"></span><span class="sk-bar"></span></div>{{end}}`))

func cardBytes(n int64, en bool) string {
	units := [...]string{"Б", "КиБ", "МиБ", "ГиБ", "ТиБ"}
	if en {
		units = [...]string{"B", "KiB", "MiB", "GiB", "TiB"}
	}
	if n < 1024 {
		return strconv.FormatInt(n, 10) + " " + units[0]
	}
	value, i := float64(n)/1024, 1
	for value >= 1024 && i < len(units)-1 {
		value /= 1024
		i++
	}
	return fmt.Sprintf("%.1f %s", value, units[i])
}

func imageCount(n int64, en bool) string {
	word := "образов"
	switch {
	case en && n == 1:
		word = "image"
	case en:
		word = "images"
	case n%100 >= 11 && n%100 <= 14:
	case n%10 == 1:
		word = "образ"
	case n%10 >= 2 && n%10 <= 4:
		word = "образа"
	}
	return strconv.FormatInt(n, 10) + " " + word
}

func summaryLinks(names []string) template.HTML {
	var links strings.Builder
	links.Grow(min(128<<10, len(names)*90))
	for _, name := range names {
		if name == "" {
			return ""
		}
		for _, c := range name {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
				return ""
			}
		}
		links.WriteString(`<a class="card" data-summary href="#/projects/`)
		links.WriteString(name)
		links.WriteString(`">`)
		links.WriteString(name)
		links.WriteString(`</a>`)
	}
	return template.HTML(links.String())
}

func renderOverview(data *api.Bootstrap) []byte {
	if data.Me["session"] != true || data.SystemInfo["limited"] == true {
		return nil
	}
	lang, _ := data.Me["language"].(string)
	if lang == "" {
		lang, _ = data.SystemInfo["ui_language"].(string)
	}
	en := lang == "en"
	tr := func(ru, english string) string {
		if en {
			return english
		}
		return ru
	}
	roles := map[store.Role]string{
		"project_admin": tr("Администратор проекта", "Project admin"),
		"maintainer":    tr("Мейнтейнер", "Maintainer"),
		"developer":     tr("Разработчик", "Developer"),
		"guest":         tr("Гость", "Guest"),
		"limited_guest": tr("Ограниченный гость", "Limited guest"),
	}
	groups := make(map[int64]*serviceBlock)
	var blocks []*serviceBlock
	for i, p := range data.Projects {
		if p.Kind == store.KindPackages {
			continue
		}
		id := int64(0)
		if p.GroupID != nil {
			id = *p.GroupID
		}
		block := groups[id]
		if block == nil {
			block = &serviceBlock{Name: p.GroupName}
			groups[id] = block
			blocks = append(blocks, block)
		}
		block.indices = append(block.indices, i)
	}
	if len(blocks) == 0 {
		return nil
	}
	order := collate.New(language.Russian)
	sort.SliceStable(blocks, func(i, j int) bool {
		if blocks[i] == groups[0] {
			return false
		}
		return blocks[j] == groups[0] || order.CompareString(blocks[i].Name, blocks[j].Name) < 0
	})
	if len(blocks) > 1 && groups[0] != nil {
		groups[0].Name = tr("Без группы", "No group")
	}
	remaining := 16
	for _, b := range blocks {
		sort.SliceStable(b.indices, func(i, j int) bool {
			return order.CompareString(data.Projects[b.indices[i]].Name, data.Projects[b.indices[j]].Name) < 0
		})
		for start := 0; start < len(b.indices); start += 24 {
			indices := b.indices[start:min(start+24, len(b.indices))]
			n := min(remaining, len(indices))
			var page servicePage
			page.More = make([]string, 0, len(indices)-n)
			for _, index := range indices[n:] {
				page.More = append(page.More, data.Projects[index].Name)
			}
			if page.Summaries = summaryLinks(page.More); page.Summaries != "" {
				page.More = nil
			}
			page.Cards = make([]serviceCard, 0, n)
			for _, index := range indices[:n] {
				p := data.Projects[index]
				card := serviceCard{Name: p.Name, Description: p.Description, Usage: cardBytes(p.UsageBytes, en), Role: roles[p.Role]}
				if card.Role == "" {
					card.Role = string(p.Role)
				}
				if p.EffectiveQuotaBytes > 0 {
					card.Usage += tr(" из ", " of ") + cardBytes(p.EffectiveQuotaBytes, en)
				}
				if p.Counts != nil {
					card.Docker = p.Counts.ByFormat["docker"]
					card.Count = imageCount(p.Counts.Images, en)
				}
				switch {
				case p.Public:
					card.Scope = "public"
					card.Visibility = tr("публичный", "public")
					card.Hint = tr("Чтение и скачивание без авторизации, в том числе из интернета, если сервер доступен извне.", "Read and download without authentication, including from the internet if the server is reachable from outside.")
				case p.Internal:
					card.Scope = "internal"
					card.Visibility = tr("внутренний", "internal")
					card.Hint = tr("Все вошедшие пользователи могут читать и скачивать. Загрузка — по ролям.", "All signed-in users can read and download. Uploads follow the roles.")
				default:
					card.Scope = "private"
					card.Visibility = tr("приватный", "private")
					card.Hint = tr("Только участники проекта и роботы с правами.", "Only project members and robots with permissions.")
				}
				page.Cards = append(page.Cards, card)
			}
			b.Pages = append(b.Pages, page)
			remaining -= n
		}

	}
	var buf bytes.Buffer
	buf.Grow(min(128<<10, len(data.Projects)*96+8192))
	err := overviewTemplate.Execute(&buf, map[string]any{
		"Lang": lang, "Title": tr("Обзор", "Overview"),
		"Subtitle": tr("Образы и пакеты всех проектов, к которым у вас есть доступ.", "Images and packages of all projects you have access to."),
		"Stats":    tr("Статистика", "Statistics"), "Integrations": tr("Интеграции", "Integrations"),
		"Services": tr("Проекты сервисов", "Service projects"), "Empty so far": tr("Пока пусто", "Empty so far"), "Blocks": blocks,
	})
	if err != nil {
		return nil
	}
	return buf.Bytes()
}
