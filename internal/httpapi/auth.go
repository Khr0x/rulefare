package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/Khr0x/rulefare/internal/tenancy"
)

// APIKeyAuthenticator resolves a full API key to its organization. The real
// implementation is tenancy.Store.
type APIKeyAuthenticator interface {
	AuthenticateAPIKey(context.Context, string) (tenancy.OrgID, error)
}

// RequireAPIKey authenticates Authorization: Bearer <api_key> and puts the
// organization in the request context before calling next. Missing, malformed,
// unknown and revoked keys all get the same 401 response. Infrastructure
// errors fail closed with a 500 and are logged without the credential.
func RequireAPIKey(auth APIKeyAuthenticator, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok {
			writeUnauthorized(w, RequestID(r.Context()))
			return
		}
		orgID, err := auth.AuthenticateAPIKey(r.Context(), token)
		if err != nil {
			if errors.Is(err, tenancy.ErrUnauthenticated) {
				writeUnauthorized(w, RequestID(r.Context()))
				return
			}
			Logger(r.Context()).Error("API key authentication failed", "error_type", fmt.Sprintf("%T", err))
			writeInternalError(w, RequestID(r.Context()))
			return
		}
		if orgID == "" {
			writeUnauthorized(w, RequestID(r.Context()))
			return
		}
		next.ServeHTTP(w, r.WithContext(tenancy.WithOrgID(r.Context(), orgID)))
	})
}

func bearerToken(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) != 1 {
		return "", false
	}
	scheme, token, ok := strings.Cut(strings.Trim(values[0], " \t"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	for _, r := range token {
		if r < '!' || r > '~' {
			return "", false
		}
	}
	return token, true
}
