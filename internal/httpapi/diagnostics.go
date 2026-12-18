package httpapi

import "net/http"

func (a *api) getDiagnostics(w http.ResponseWriter, _ *http.Request) {
	d := a.diag()
	// The contract has arrays, never null, so an empty pool still validates.
	d.PauseReasons = nonNil(d.PauseReasons)
	d.Providers = nonNil(d.Providers)
	for i := range d.Providers {
		d.Providers[i].Conns = nonNil(d.Providers[i].Conns)
	}
	writeJSON(w, http.StatusOK, d)
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
