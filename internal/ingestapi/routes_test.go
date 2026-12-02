package ingestapi

import (
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/berkegenckaya/shotline/internal/chat"
	"github.com/berkegenckaya/shotline/openapi"
)

// recorder is an httpx.Router that only writes down patterns.
type recorder struct{ patterns []string }

func (r *recorder) Handle(pattern string, _ http.Handler) {
	r.patterns = append(r.patterns, pattern)
}

func (r *recorder) HandleFunc(pattern string, _ func(http.ResponseWriter, *http.Request)) {
	r.patterns = append(r.patterns, pattern)
}

// TestRoutesMatchOpenAPI fails when a route is added, removed or renamed
// in the code but not in openapi/openapi.yaml, or the other way round.
// The description is written by hand; this keeps it honest.
func TestRoutesMatchOpenAPI(t *testing.T) {
	rec := &recorder{}
	// Nothing is called while routes are registered, so no database or
	// model is needed: the handlers only keep what they are given.
	register(rec, deps{
		secret:    []byte("test"),
		chatModel: chat.Fake{},
		log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	var code []string
	for _, p := range rec.patterns {
		method, path, ok := strings.Cut(p, " ")
		if !ok {
			continue // the catch-all 404 for unknown paths, not an API route
		}
		// "/{$}" is the mux's spelling of "exactly /".
		code = append(code, method+" "+strings.TrimSuffix(path, "{$}"))
	}

	spec := specOperations(t)

	for _, op := range code {
		if !slices.Contains(spec, op) {
			t.Errorf("%s is served but missing from openapi.yaml", op)
		}
	}
	for _, op := range spec {
		if !slices.Contains(code, op) {
			t.Errorf("%s is in openapi.yaml but no route serves it", op)
		}
	}
	if len(code) != len(spec) {
		t.Errorf("%d routes in the code, %d operations in openapi.yaml", len(code), len(spec))
	}
}

// specOperations lists "METHOD /path" for every operation in the description.
func specOperations(t *testing.T) []string {
	t.Helper()
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := yaml.Unmarshal(openapi.Spec, &doc); err != nil {
		t.Fatalf("parse openapi.yaml: %v", err)
	}
	methods := []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}
	var ops []string
	for path, item := range doc.Paths {
		for key := range item {
			if slices.Contains(methods, key) { // skip path-level keys like "parameters"
				ops = append(ops, strings.ToUpper(key)+" "+path)
			}
		}
	}
	if len(ops) == 0 {
		t.Fatal("openapi.yaml has no operations")
	}
	return ops
}
