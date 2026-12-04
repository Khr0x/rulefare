package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Khr0x/rulefare/internal/tenancy"
)

// maxJSONBody bounds an organization update. These payloads are tiny, so the
// limit only protects the server from oversized or accidental input.
const maxJSONBody = 1 << 20

// TenancyStore is the subset of tenancy.Store the HTTP API needs. The OrgID
// passed to every method comes from the authenticated credential.
type TenancyStore interface {
	APIKeyAuthenticator
	GetOrganization(context.Context, tenancy.OrgID) (tenancy.Organization, error)
	UpdateOrganization(context.Context, tenancy.OrgID, tenancy.OrganizationUpdate) (tenancy.Organization, error)
	ListAPIKeys(context.Context, tenancy.OrgID) ([]tenancy.APIKey, error)
	CreateAPIKey(context.Context, tenancy.OrgID) (tenancy.APIKey, string, error)
	RevokeAPIKey(context.Context, tenancy.OrgID, string) error
}

type tenancyHandlers struct {
	store TenancyStore
}

type organizationResponse struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Currency  string    `json:"currency"`
	CreatedAt time.Time `json:"created_at"`
}

type apiKeyResponse struct {
	ID        string     `json:"id"`
	Prefix    string     `json:"prefix"`
	CreatedAt time.Time  `json:"created_at"`
	RevokedAt *time.Time `json:"revoked_at"`
}

type createdAPIKeyResponse struct {
	apiKeyResponse
	APIKey string `json:"api_key"`
}

type updateOrganizationRequest struct {
	Name     json.RawMessage `json:"name"`
	Currency json.RawMessage `json:"currency"`
	// OrganizationID is accepted only to be ignored. The tenant always comes
	// from the authenticated key; the field never reaches the store.
	OrganizationID json.RawMessage `json:"organization_id"`
}

func tenancyRoutes(store TenancyStore) http.Handler {
	h := &tenancyHandlers{store: store}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/organization", h.getOrganization)
	mux.HandleFunc("PATCH /v1/organization", h.updateOrganization)
	mux.HandleFunc("GET /v1/api-keys", h.listAPIKeys)
	mux.HandleFunc("POST /v1/api-keys", h.createAPIKey)
	mux.HandleFunc("DELETE /v1/api-keys/{id}", h.revokeAPIKey)
	return logIgnoredOrganizationID(mux)
}

// logIgnoredOrganizationID records an attempt to select the tenant through the
// query string. The organization always comes from the credential, so the
// value is ignored and never logged.
func logIgnoredOrganizationID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hasOrganizationIDQuery(r.URL.RawQuery) {
			Logger(r.Context()).Warn("ignoring organization_id from request query")
		}
		next.ServeHTTP(w, r)
	})
}

// hasOrganizationIDQuery inspects raw pairs because URL.Query drops a
// parameter whose value cannot be decoded. Detection must not depend on the
// value's encoding.
func hasOrganizationIDQuery(rawQuery string) bool {
	for _, pair := range strings.Split(rawQuery, "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key == "organization_id" {
			return true
		}
		if decoded, err := url.QueryUnescape(key); err == nil && decoded == "organization_id" {
			return true
		}
	}
	return false
}

func (h *tenancyHandlers) getOrganization(w http.ResponseWriter, r *http.Request) {
	orgID, ok := authenticatedOrg(w, r)
	if !ok {
		return
	}
	org, err := h.store.GetOrganization(r.Context(), orgID)
	if err != nil {
		h.writeTenancyError(w, r, "get organization", err)
		return
	}
	writeJSON(w, r, http.StatusOK, newOrganizationResponse(org))
}

func (h *tenancyHandlers) updateOrganization(w http.ResponseWriter, r *http.Request) {
	orgID, ok := authenticatedOrg(w, r)
	if !ok {
		return
	}
	var body updateOrganizationRequest
	data, ok := decodeJSON(w, r, &body)
	// Log presence before returning on any decode failure: the field must be
	// recorded even when another field makes the body invalid. The value is
	// never logged.
	if hasTopLevelKey(data, "organization_id") {
		Logger(r.Context()).Warn("ignoring organization_id from request body")
	}
	if !ok {
		return
	}
	if len(body.OrganizationID) != 0 {
		if bytes.Equal(bytes.TrimSpace(body.OrganizationID), []byte("null")) {
			writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
				"organization_id must not be null", RequestID(r.Context()))
			return
		}
	}
	name, err := optionalString(body.Name)
	if err != nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"name must be a string", RequestID(r.Context()))
		return
	}
	currency, err := optionalString(body.Currency)
	if err != nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"currency must be a string", RequestID(r.Context()))
		return
	}
	if name == nil && currency == nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"at least one of name or currency is required", RequestID(r.Context()))
		return
	}

	org, err := h.store.UpdateOrganization(r.Context(), orgID, tenancy.OrganizationUpdate{
		Name:     name,
		Currency: currency,
	})
	if err != nil {
		h.writeTenancyError(w, r, "update organization", err)
		return
	}
	writeJSON(w, r, http.StatusOK, newOrganizationResponse(org))
}

func (h *tenancyHandlers) listAPIKeys(w http.ResponseWriter, r *http.Request) {
	orgID, ok := authenticatedOrg(w, r)
	if !ok {
		return
	}
	keys, err := h.store.ListAPIKeys(r.Context(), orgID)
	if err != nil {
		h.writeTenancyError(w, r, "list API keys", err)
		return
	}
	body := make([]apiKeyResponse, 0, len(keys))
	for _, key := range keys {
		body = append(body, newAPIKeyResponse(key))
	}
	writeJSON(w, r, http.StatusOK, body)
}

func (h *tenancyHandlers) createAPIKey(w http.ResponseWriter, r *http.Request) {
	orgID, ok := authenticatedOrg(w, r)
	if !ok {
		return
	}
	key, token, err := h.store.CreateAPIKey(r.Context(), orgID)
	if err != nil {
		h.writeTenancyError(w, r, "create API key", err)
		return
	}
	w.Header().Set("Location", "/v1/api-keys/"+key.ID)
	writeJSON(w, r, http.StatusCreated, createdAPIKeyResponse{
		apiKeyResponse: newAPIKeyResponse(key),
		APIKey:         token,
	})
}

func (h *tenancyHandlers) revokeAPIKey(w http.ResponseWriter, r *http.Request) {
	orgID, ok := authenticatedOrg(w, r)
	if !ok {
		return
	}
	err := h.store.RevokeAPIKey(r.Context(), orgID, r.PathValue("id"))
	if err != nil {
		h.writeTenancyError(w, r, "revoke API key", err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// writeTenancyError maps domain errors to stable responses. Unknown errors
// fail closed with a generic 500 and are logged by type only.
func (h *tenancyHandlers) writeTenancyError(w http.ResponseWriter, r *http.Request, operation string, err error) {
	requestID := RequestID(r.Context())
	switch {
	case errors.Is(err, tenancy.ErrInvalidOrganization):
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request", err.Error(), requestID)
	case errors.Is(err, tenancy.ErrOrganizationNotFound), errors.Is(err, tenancy.ErrAPIKeyNotFound), errors.Is(err, tenancy.ErrInvalidUUID):
		writeProblemDetail(w, http.StatusNotFound, "NOT_FOUND", "Not Found", "", requestID)
	default:
		Logger(r.Context()).Error(operation+" failed", "error_type", errorType(err))
		writeInternalError(w, requestID)
	}
}

func authenticatedOrg(w http.ResponseWriter, r *http.Request) (tenancy.OrgID, bool) {
	orgID, ok := tenancy.OrgIDFromContext(r.Context())
	if !ok {
		// RequireAPIKey should have rejected this request already.
		writeUnauthorized(w, RequestID(r.Context()))
		return "", false
	}
	return orgID, true
}

// optionalString distinguishes an omitted field (nil, nil) from a JSON null or
// a value of the wrong type (nil, error).
func optionalString(raw json.RawMessage) (*string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, errors.New("null is not a string")
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	return &value, nil
}

func newOrganizationResponse(org tenancy.Organization) organizationResponse {
	return organizationResponse{
		ID:        string(org.ID),
		Name:      org.Name,
		Currency:  org.Currency,
		CreatedAt: org.CreatedAt,
	}
}

func newAPIKeyResponse(key tenancy.APIKey) apiKeyResponse {
	return apiKeyResponse{
		ID:        key.ID,
		Prefix:    key.Prefix,
		CreatedAt: key.CreatedAt,
		RevokedAt: key.RevokedAt,
	}
}

// decodeJSON reads exactly one JSON object with no unknown fields. It writes
// the response itself and returns the raw body even when validation fails, so
// callers can log ignored fields that were present. The body may be nil when
// it was never read, for example on an unsupported Content-Type.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) ([]byte, bool) {
	requestID := RequestID(r.Context())
	contentTypes := r.Header.Values("Content-Type")
	if len(contentTypes) != 1 {
		writeProblemDetail(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE",
			"Unsupported Media Type", "Content-Type must be a single application/json value", requestID)
		return nil, false
	}
	if !validContentType(contentTypes[0]) {
		writeProblemDetail(w, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE",
			"Unsupported Media Type", "Content-Type must be application/json", requestID)
		return nil, false
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeProblemDetail(w, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE",
				"Payload Too Large", "request body exceeds the allowed size", requestID)
			return data, false
		}
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}
	// encoding/json replaces invalid UTF-8 with U+FFFD instead of failing.
	// Reject it so a malformed body cannot silently change the stored name.
	if !utf8.Valid(data) {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}
	// encoding/json silently keeps the last value of a duplicate key. Reject
	// duplicates before a valid value can hide an invalid one, then reject
	// NUL and unpaired surrogates that the decoder would turn into U+FFFD.
	duplicate, err := containsDuplicateKeys(data)
	if err != nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}
	nul, err := containsNULString(data)
	if err != nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}
	if duplicate || nul || containsUnpairedSurrogate(data) {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"invalid JSON body", requestID)
		return data, false
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		writeProblemDetail(w, http.StatusBadRequest, "INVALID_REQUEST", "Bad Request",
			"body must contain a single JSON object", requestID)
		return data, false
	}
	return data, true
}

// hasTopLevelKey reports whether data contains name as a top-level object key.
// It scans bytes instead of parsing JSON so a malformed value for an earlier
// field cannot hide an ignored tenant selector. This is best effort: the body
// is still rejected by the strict decoder.
func hasTopLevelKey(data []byte, name string) bool {
	depth := 0
	arrayDepth := 0
	inString := false
	escaped := false
	expectingKey := false
	keyStart := 0
	for i, c := range data {
		if inString {
			if escaped {
				escaped = false
				continue
			}
			switch c {
			case '\\':
				escaped = true
			case '"':
				inString = false
				if depth == 1 && arrayDepth == 0 && expectingKey {
					if key, err := strconv.Unquote(string(data[keyStart : i+1])); err == nil && asciiEqualFold(key, name) {
						return true
					}
					expectingKey = false
				}
			}
			continue
		}
		switch c {
		case '"':
			inString = true
			keyStart = i
		case '{':
			depth++
			if depth == 1 && arrayDepth == 0 {
				expectingKey = true
			}
		case '}':
			if depth > 0 {
				depth--
			}
		case '[':
			arrayDepth++
		case ']':
			if arrayDepth > 0 {
				arrayDepth--
			}
		case ',':
			if depth == 1 && arrayDepth == 0 {
				expectingKey = true
			}
		}
	}
	return false
}

// containsDuplicateKeys walks every object because encoding/json keeps only
// the last value of a repeated key. Keys are compared case-insensitively,
// matching encoding/json's struct-field matching.
func containsDuplicateKeys(data []byte) (bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return scanDuplicateObjects(decoder)
}

func scanDuplicateObjects(decoder *json.Decoder) (bool, error) {
	token, err := decoder.Token()
	if err != nil {
		return false, err
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return false, nil
	}
	switch delim {
	case '{':
		seen := map[string]struct{}{}
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return false, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return false, errors.New("JSON object key is not a string")
			}
			canonical := strings.ToLower(key)
			if _, duplicate := seen[canonical]; duplicate {
				return true, nil
			}
			seen[canonical] = struct{}{}
			if duplicate, err := scanDuplicateObjects(decoder); duplicate || err != nil {
				return duplicate, err
			}
		}
		if _, err := decoder.Token(); err != nil { // closing '}'
			return false, err
		}
	case '[':
		for decoder.More() {
			if duplicate, err := scanDuplicateObjects(decoder); duplicate || err != nil {
				return duplicate, err
			}
		}
		if _, err := decoder.Token(); err != nil { // closing ']'
			return false, err
		}
	}
	return false, nil
}

func containsNULString(data []byte) (bool, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber() // Keep scanning past numbers outside float64 range.
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if value, ok := token.(string); ok && strings.IndexByte(value, 0) >= 0 {
			return true, nil
		}
	}
}

// containsUnpairedSurrogate walks JSON strings in the raw bytes and validates
// \uXXXX surrogate pairs. encoding/json replaces an unpaired surrogate with
// U+FFFD, which PostgreSQL would store as data corruption. A literal U+FFFD is
// still allowed, as are valid pairs.
func containsUnpairedSurrogate(data []byte) bool {
	inString := false
	for i := 0; i < len(data); i++ {
		switch {
		case !inString:
			if data[i] == '"' {
				inString = true
			}
		case data[i] == '"':
			inString = false
		case data[i] != '\\':
			// Regular string byte.
		case i+1 >= len(data):
			return false // Truncated; the JSON decoder reports it.
		default:
			i++
			if data[i] != 'u' {
				continue
			}
			unit, ok := hex4(data[i+1:])
			if !ok {
				return false // Malformed escape; the JSON decoder reports it.
			}
			i += 4
			switch {
			case unit >= 0xD800 && unit <= 0xDBFF:
				if i+6 >= len(data) || data[i+1] != '\\' || data[i+2] != 'u' {
					return true
				}
				low, ok := hex4(data[i+3:])
				if !ok {
					return false
				}
				if low < 0xDC00 || low > 0xDFFF {
					return true
				}
				i += 6
			case unit >= 0xDC00 && unit <= 0xDFFF:
				return true
			}
		}
	}
	return false
}

func hex4(data []byte) (uint16, bool) {
	if len(data) < 4 {
		return 0, false
	}
	var value uint16
	for _, c := range data[:4] {
		value <<= 4
		switch {
		case c >= '0' && c <= '9':
			value |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			value |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

// validContentType accepts exactly application/json with an optional
// charset=utf-8 parameter. Parameters are parsed by hand so extended syntax
// (charset*, continuations) cannot normalize into an accepted value. Spaces
// around the separator and equals sign are allowed; spaces inside the quoted
// value are not.
func validContentType(value string) bool {
	parts := strings.Split(strings.Trim(value, " \t"), ";")
	if !asciiEqualFold(strings.Trim(parts[0], " \t"), "application/json") {
		return false
	}
	if len(parts) == 1 {
		return true
	}
	if len(parts) != 2 {
		return false
	}
	name, parameterValue, ok := strings.Cut(parts[1], "=")
	if !ok || !asciiEqualFold(strings.Trim(name, " \t"), "charset") {
		return false
	}
	parameterValue = strings.Trim(parameterValue, " \t")
	return asciiEqualFold(parameterValue, "utf-8") || asciiEqualFold(parameterValue, `"utf-8"`)
}

// asciiEqualFold compares ASCII tokens without Unicode case folding, which
// would equate characters such as 'ſ' with 's'.
func asciiEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func writeJSON(w http.ResponseWriter, r *http.Request, status int, body any) {
	data, err := json.Marshal(body)
	if err != nil {
		Logger(r.Context()).Error("encode response failed", "error_type", errorType(err))
		writeInternalError(w, RequestID(r.Context()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	w.Write(append(data, '\n'))
}

func errorType(err error) string {
	return fmt.Sprintf("%T", err)
}
