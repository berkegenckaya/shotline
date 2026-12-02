package httpx

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// recordSpans swaps in a tracer provider that keeps finished spans in
// memory, and restores the previous one when the test ends.
func recordSpans(t *testing.T) *tracetest.SpanRecorder {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	prev := otel.GetTracerProvider()
	otel.SetTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)))
	t.Cleanup(func() { otel.SetTracerProvider(prev) })
	return rec
}

func TestTraceNamesSpanByRoute(t *testing.T) {
	rec := recordSpans(t)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sessions/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /healthz", Liveness)
	// The same order as the services: a middleware that copies the
	// request sits between the span and the mux.
	h := Chain(NameSpanByRoute(mux), Trace("test"), WithRequestID)

	for _, path := range []string{"/v1/sessions/abc", "/healthz"} {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("got %d spans, want 1 (health checks are not traced)", len(spans))
	}
	if got, want := spans[0].Name(), "GET /v1/sessions/{id}"; got != want {
		t.Errorf("span name = %q, want %q", got, want)
	}
}
