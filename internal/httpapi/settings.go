package httpapi

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/srliao/snzbd/internal/core/settings"
)

// mask stands in for a set password in responses. A PUT that sends it back
// keeps the stored password.
const mask = "[redacted]"

const maxSettingsBody = 1 << 20

func (a *api) getSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, settingsDTO(a.eng.Settings()))
}

func (a *api) putSettings(w http.ResponseWriter, r *http.Request) {
	var in Settings
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSettingsBody)).Decode(&in); err != nil {
		badRequest(w, "settings: "+err.Error())
		return
	}
	s, err := fromDTO(in, a.eng.Settings())
	if err == nil {
		err = a.eng.UpdateSettings(r.Context(), s)
	}
	if err != nil {
		a.writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, settingsDTO(a.eng.Settings()))
}

func (a *api) listCategories(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, CategoryList{Categories: settingsDTO(a.eng.Settings()).Categories})
}

func (a *api) listProviders(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, ProviderList{Providers: settingsDTO(a.eng.Settings()).Providers})
}

func settingsDTO(s settings.Settings) Settings {
	out := Settings{
		Providers:  make([]Provider, len(s.Providers)),
		Categories: make([]Category, len(s.Categories)),
		Cleanup:    Cleanup{ArrDelete: s.Cleanup.ArrDelete, Days: s.Cleanup.Days},
		ApiKey:     string(s.APIKey),
	}
	for i, p := range s.Providers {
		out.Providers[i] = Provider{
			Host: p.Host, Port: p.Port, User: p.User, Connections: p.Connections,
			Group: p.Group, PipelineDepth: p.PipelineDepth,
		}
		if p.Password != "" {
			out.Providers[i].Password = mask
		}
	}
	for i, c := range s.Categories {
		out.Categories[i] = Category{Name: c.Name, Folder: c.Folder, Default: c.Default}
	}
	return out
}

// fromDTO turns a PUT body into settings. A masked password takes the
// stored password of the provider with the same host and user, so moving
// or removing other providers does not lose it.
func fromDTO(in Settings, stored settings.Settings) (settings.Settings, error) {
	s := settings.Settings{
		Providers:  make([]settings.Provider, len(in.Providers)),
		Categories: make([]settings.Category, len(in.Categories)),
		Cleanup:    settings.Cleanup{ArrDelete: in.Cleanup.ArrDelete, Days: in.Cleanup.Days},
		APIKey:     settings.Secret(in.ApiKey),
	}
	var verr settings.ValidationError
	for i, p := range in.Providers {
		s.Providers[i] = settings.Provider{
			Host: p.Host, Port: p.Port, User: p.User, Password: settings.Secret(p.Password),
			Connections: p.Connections, Group: p.Group, PipelineDepth: p.PipelineDepth,
		}
		if p.Password != mask {
			continue
		}
		pw, ok := storedPassword(stored.Providers, p.Host, p.User)
		if !ok {
			verr.Fields = append(verr.Fields, settings.FieldError{
				Field: fmt.Sprintf("providers[%d].password", i),
				Msg:   "no stored password for this host and user; enter the password",
			})
		}
		s.Providers[i].Password = pw
	}
	for i, c := range in.Categories {
		s.Categories[i] = settings.Category{Name: c.Name, Folder: c.Folder, Default: c.Default}
	}
	if len(verr.Fields) > 0 {
		return s, &verr
	}
	return s, nil
}

func storedPassword(ps []settings.Provider, host, user string) (settings.Secret, bool) {
	for _, p := range ps {
		if strings.EqualFold(p.Host, host) && p.User == user && p.Password != "" {
			return p.Password, true
		}
	}
	return "", false
}
