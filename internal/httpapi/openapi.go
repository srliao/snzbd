package httpapi

import (
	_ "embed"
	"net/http"

	"sigs.k8s.io/yaml"
)

//go:generate go tool oapi-codegen -config oapi-codegen.yaml openapi.yaml

//go:embed openapi.yaml
var specYAML []byte

var specJSON = func() []byte {
	b, err := yaml.YAMLToJSON(specYAML)
	if err != nil {
		panic("httpapi: openapi.yaml: " + err.Error())
	}
	return b
}()

func getOpenAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(specJSON)
}
