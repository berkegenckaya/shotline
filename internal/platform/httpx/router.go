package httpx

import "net/http"

// Router is the part of *http.ServeMux that handlers register routes on.
// Taking it instead of the mux lets a test see every route a service
// mounts, which the mux itself cannot list.
type Router interface {
	Handle(pattern string, handler http.Handler)
	HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request))
}

var _ Router = (*http.ServeMux)(nil)
