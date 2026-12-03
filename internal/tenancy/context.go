package tenancy

import "context"

type orgIDContextKey struct{}

// WithOrgID returns ctx carrying the authenticated organization.
func WithOrgID(ctx context.Context, id OrgID) context.Context {
	return context.WithValue(ctx, orgIDContextKey{}, id)
}

// OrgIDFromContext returns the authenticated organization, if any.
func OrgIDFromContext(ctx context.Context) (OrgID, bool) {
	id, ok := ctx.Value(orgIDContextKey{}).(OrgID)
	return id, ok && id != ""
}
