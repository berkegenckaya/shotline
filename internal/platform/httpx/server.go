// Package httpx contains the small amount of HTTP plumbing every service
// shares: server lifecycle, middleware, JSON helpers and RFC 9457 errors.
package httpx

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"
)

// Serve runs srv until ctx is cancelled, then shuts it down gracefully:
// it stops accepting new connections and waits up to shutdownTimeout for
// in-flight requests to finish. Cloud Run sends SIGTERM and gives ~10s.
func Serve(ctx context.Context, srv *http.Server, shutdownTimeout time.Duration, log *slog.Logger) error {
	errCh := make(chan error, 1)
	go func() {
		log.Info("http server listening", "addr", srv.Addr)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		return err // failed to start (e.g. port in use)
	case <-ctx.Done():
	}

	log.Info("shutting down http server")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return err
	}
	return <-errCh
}

// NewServer returns an http.Server with timeouts set. The zero-value server
// has no timeouts, which lets slow clients hold connections forever.
func NewServer(addr string, h http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		// WriteTimeout is left at 0 because SSE streams are long-lived;
		// regular handlers get a per-request deadline from middleware instead.
		IdleTimeout: 60 * time.Second,
	}
}
