package httpx

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

// Trace starts a span for each request, continuing the caller's trace
// when the request carries a traceparent header. Health checks are left
// out: probes hit them every few seconds and say nothing about a shot.
//
// It must be the outermost middleware, so the span covers the others.
func Trace(service string) Middleware {
	return otelhttp.NewMiddleware(service,
		otelhttp.WithFilter(func(r *http.Request) bool {
			return r.URL.Path != "/healthz" && r.URL.Path != "/readyz"
		}),
	)
}

// NameSpanByRoute names the request's span after the route the mux
// matched ("POST /v1/sessions/{id}/shots"), so traces group by endpoint
// rather than by raw path.
//
// It must wrap the mux directly. The mux records the route on the
// *http.Request it is given, and every middleware that adds a context
// value passes on a copy; only the handler right outside the mux holds
// the copy the mux writes to.
func NameSpanByRoute(mux http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r)
		if r.Pattern == "" {
			return
		}
		span := trace.SpanFromContext(r.Context())
		span.SetName(r.Pattern)
		span.SetAttributes(attribute.String("http.route", r.Pattern))
	})
}
