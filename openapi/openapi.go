// Package openapi holds the OpenAPI description of the ingest-api service and
// serves it. The description is written by hand; a test in ingestapi
// checks that it names exactly the routes the service mounts.
package openapi

import (
	_ "embed" // for go:embed
	"net/http"
)

// Spec is openapi/openapi.yaml, embedded so every binary serves the
// description of the code it was built from.
//
//go:embed openapi.yaml
var Spec []byte

// Serve answers GET /openapi.yaml.
func Serve(w http.ResponseWriter, _ *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "application/yaml")
	h.Set("Cache-Control", "public, max-age=300")
	// The description is public; let browser-based API viewers fetch it.
	h.Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(Spec)
}
