package main

import (
	"github.com/srliao/snzbd/internal/engine"
	"github.com/srliao/snzbd/internal/httpapi"
	"github.com/srliao/snzbd/internal/usenet"
)

// diagnostics joins the pool's and the engine's live state. It reads no
// Prometheus series.
func diagnostics(p usenet.Snapshot, st engine.Status) httpapi.Diagnostics {
	d := httpapi.Diagnostics{
		Buffers:      p.Buffers,
		BuffersInUse: p.BuffersInUse,
		Capacity:     p.Capacity,
		IdleReason:   httpapi.IdleReason(st.Idle),
		Speed:        st.Speed,
	}
	if st.UnknownComplete != nil {
		d.UnknownComplete = &st.UnknownComplete
	}
	for _, r := range st.PauseReasons {
		d.PauseReasons = append(d.PauseReasons, httpapi.PauseReason(r))
	}
	for _, pr := range p.Providers {
		pd := httpapi.ProviderDiagnostics{
			Name:        pr.Name,
			Group:       pr.Group,
			Connections: pr.Connections,
			Served:      pr.Served,
			Missing:     pr.Missing,
			Backfilled:  pr.Backfilled,
		}
		if !pr.BackoffUntil.IsZero() {
			pd.BackoffUntil = &pr.BackoffUntil
		}
		for _, c := range pr.Conns {
			pd.Conns = append(pd.Conns, httpapi.ConnDiagnostics{Lane: c.Lane, State: c.State, InFlight: c.InFlight})
		}
		d.Providers = append(d.Providers, pd)
	}
	return d
}
