// Package httpapi exposes the platform over HTTP.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// NewHandler returns the root handler with request IDs, trace context,
// access logs and panic recovery. /readyz passes only when every check
// passes. Every /v1 route requires an API key and receives its organization
// from that credential. A nil store disables /v1 routes; serve always supplies
// one.
func NewHandler(logger *slog.Logger, store TenancyStore, checks ...Check) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", readyz(checks))
	if store != nil {
		// Register the bare prefix too: ServeMux would otherwise redirect
		// /v1 to /v1/ before RequireAPIKey can return the uniform 401.
		routes := RequireAPIKey(store, tenancyRoutes(store))
		mux.Handle("/v1", routes)
		mux.Handle("/v1/", routes)
	}
	return observe(logger, mux)
}

// Serve runs h on ln until ctx is cancelled, then stops accepting
// connections and waits up to shutdownTimeout for in-flight requests. It
// returns nil after a clean shutdown.
func Serve(ctx context.Context, ln net.Listener, h http.Handler, shutdownTimeout time.Duration) error {
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	select {
	case err := <-served:
		return fmt.Errorf("serve: %w", err)
	case <-ctx.Done():
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		srv.Close()
		return fmt.Errorf("shutdown after %s: %w", shutdownTimeout, err)
	}
	if err := <-served; !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	return nil
}
