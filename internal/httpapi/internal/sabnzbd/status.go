package sabnzbd

import "net/http"

type versionReply struct {
	Version string `json:"version"`
}

func (h *handler) version(*http.Request) (any, error) { return versionReply{version}, nil }

type fullStatusReply struct {
	Status fullStatus `json:"status"`
}

// fullStatus is the part of SABnzbd's fullstatus that Sonarr and Radarr
// read (completedir), plus the pause state.
type fullStatus struct {
	CompleteDir string     `json:"completedir"`
	Paused      bool       `json:"paused"`
	PausedAll   bool       `json:"paused_all"`
	PauseInt    string     `json:"pause_int"`
	Servers     []struct{} `json:"servers"`
	Warnings    []struct{} `json:"warnings"`
	Version     string     `json:"version"`
}

func (h *handler) fullStatus(*http.Request) (any, error) {
	return fullStatusReply{fullStatus{
		CompleteDir: h.complete,
		Paused:      len(h.eng.Status().PauseReasons) > 0,
		PauseInt:    "0",
		Servers:     []struct{}{},
		Warnings:    []struct{}{},
		Version:     version,
	}}, nil
}
