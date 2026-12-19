package api

import (
	"net/http"

	"anchorage/internal/app"
	"anchorage/internal/auth"
)

func (m *Module) bootstrap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	p := principal(r)
	if p.Kind != auth.KindUser {
		deny(w, r)
		return
	}
	data, err := m.BootstrapData(r)
	if err != nil {
		m.storeErr(w, r, err, "user")
		return
	}
	app.WriteJSON(w, http.StatusOK, data)
}

type Bootstrap struct {
	Me         map[string]any `json:"me"`
	SystemInfo map[string]any `json:"systeminfo"`
	Projects   []*projectView `json:"projects"`
	Groups     []*groupView   `json:"groups"`
}

func (m *Module) BootstrapData(r *http.Request) (*Bootstrap, error) {
	p := principal(r)
	if p.Kind != auth.KindUser {
		return nil, auth.ErrInvalidCredentials
	}
	projects, roles, err := m.listableProjects(r)
	if err != nil {
		return nil, err
	}
	me, err := m.profileData(r, projects, roles)
	if err != nil {
		return nil, err
	}
	groups, err := m.d.Store.ListGroups(r.Context())
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(groups))
	for _, g := range groups {
		names[g.ID] = g.Name
	}
	var counts map[int64]int
	if len(groups) > 0 {
		if p.Has(auth.CapGroups) && !p.ReadsAll() {
			counts, err = m.d.Store.GroupProjectCounts(r.Context())
			if err != nil {
				return nil, err
			}
		} else {
			counts = projectGroupCounts(projects)
		}
	}
	views, err := m.projectViews(r, "", projects, roles, names)
	if err != nil {
		return nil, err
	}
	return &Bootstrap{
		Me: me, SystemInfo: m.systemInfoData(r), Projects: views, Groups: groupViews(groups, counts, p.Has(auth.CapGroups)),
	}, nil
}
