// Package httpapi exposes the platform over HTTP.
package httpapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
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
	router := newRouter(http.NewServeMux(), http.NewServeMux(), store, checks)
	return observe(logger, router)
}

// ServeMux does not expose its registered patterns. The OpenAPI test records
// them while building the same router that serves requests.
type routeMux interface {
	http.Handler
	Handle(string, http.Handler)
	HandleFunc(string, func(http.ResponseWriter, *http.Request))
}

func newRouter(mux, v1 routeMux, store TenancyStore, checks []Check) http.Handler {
	mux.HandleFunc("GET /healthz", healthz)
	mux.HandleFunc("GET /readyz", readyz(checks))
	if store == nil {
		return mux
	}

	registerTenancyRoutes(v1, store)
	routes := logIgnoredOrganizationID(v1)
	// Register the bare prefix too: ServeMux would otherwise redirect
	// /v1 to /v1/ before authentication.
	mux.Handle("/v1", routes)
	mux.Handle("/v1/", routes)
	return requireAPIKeyForV1(store, mux)
}

// requireAPIKeyForV1 authenticates every path that normalizes to /v1 or
// /v1/... before ServeMux cleans or redirects it. Without this guard, paths
// such as /v1//organization would receive a 307 without a credential.
func requireAPIKeyForV1(auth APIKeyAuthenticator, next http.Handler) http.Handler {
	protected := RequireAPIKey(auth, next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isV1Path(r.URL) {
			protected.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isV1Path reports whether ServeMux could resolve u to /v1 or /v1/... . It
// checks the decoded path and the escaped path, because ServeMux cleans and
// matches the escaped form. Raw prefixes cover CONNECT, whose path ServeMux
// does not canonicalize. The first escaped segment is unescaped because
// ServeMux matches patterns against unescaped segments.
func isV1Path(u *url.URL) bool {
	for _, candidate := range []string{u.Path, u.EscapedPath()} {
		if candidate == "/v1" || strings.HasPrefix(candidate, "/v1/") {
			return true
		}
	}
	if cleaned := path.Clean(u.Path); cleaned == "/v1" || strings.HasPrefix(cleaned, "/v1/") {
		return true
	}
	escaped := path.Clean(u.EscapedPath())
	if escaped == "/v1" || strings.HasPrefix(escaped, "/v1/") {
		return true
	}
	first, _, _ := strings.Cut(strings.TrimPrefix(escaped, "/"), "/")
	first, err := url.PathUnescape(first)
	return err == nil && first == "v1"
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
