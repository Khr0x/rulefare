// Package httpapi exposes the platform over HTTP.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path"
	"strings"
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
	handler := http.Handler(mux)
	if store != nil {
		// Register the bare prefix too: ServeMux would otherwise redirect
		// /v1 to /v1/ before authentication.
		routes := tenancyRoutes(store)
		mux.Handle("/v1", routes)
		mux.Handle("/v1/", routes)
		handler = requireAPIKeyForV1(store, handler)
	}
	return observe(logger, handler)
}

// requireAPIKeyForV1 authenticates every path that normalizes to /v1 or
// /v1/... before ServeMux cleans or redirects it. Without this guard, paths
// such as /v1//organization would receive a 307 without a credential.
func requireAPIKeyForV1(auth APIKeyAuthenticator, next http.Handler) http.Handler {
	protected := RequireAPIKey(auth, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleaned := path.Clean(r.URL.Path)
		if cleaned == "/v1" || strings.HasPrefix(cleaned, "/v1/") {
			protected.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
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
