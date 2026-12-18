package sabnzbd

import (
	"net/http"
	"strconv"
)

type configReply struct {
	Config config `json:"config"`
}

// config is the part of SABnzbd's get_config that Sonarr and Radarr read.
type config struct {
	Misc       misc       `json:"misc"`
	Categories []category `json:"categories"`
	Servers    []struct{} `json:"servers"`
}

type misc struct {
	CompleteDir            string `json:"complete_dir"`
	PreCheck               int    `json:"pre_check"`
	HistoryRetention       string `json:"history_retention"`
	HistoryRetentionOption string `json:"history_retention_option"`
	HistoryRetentionNumber int    `json:"history_retention_number"`
}

type category struct {
	Dir      string `json:"dir"`
	Name     string `json:"name"`
	Newzbin  string `json:"newzbin"`
	Order    int    `json:"order"`
	PP       string `json:"pp"`
	Priority int    `json:"priority"`
	Script   string `json:"script"`
}

func (h *handler) getConfig(*http.Request) (any, error) {
	set := h.eng.Settings()
	cats := make([]category, len(set.Categories))
	for i, c := range set.Categories {
		cats[i] = category{Dir: c.Folder, Name: c.Name, Order: i, PP: "3", Priority: prioDefault, Script: "None"}
	}
	// With the *arr cleanup rule on, completed *arr jobs go after Days, which
	// is SABnzbd's "days-delete" retention. Sonarr warns below 14 days.
	retention := misc{CompleteDir: h.complete, HistoryRetentionOption: "all"}
	if set.Cleanup.ArrDelete {
		retention.HistoryRetentionOption = "days-delete"
		retention.HistoryRetentionNumber = set.Cleanup.Days
		retention.HistoryRetention = strconv.Itoa(set.Cleanup.Days) + "d"
	}
	return configReply{config{Misc: retention, Categories: cats, Servers: []struct{}{}}}, nil
}
