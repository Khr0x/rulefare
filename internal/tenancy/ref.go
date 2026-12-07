package tenancy

import (
	"errors"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxOpaqueRefLength bounds a customer reference so it stays a compact
// identifier in requests and logs.
const maxOpaqueRefLength = 128

// OpaqueRef is a reference to a customer stored in another system. The core
// never receives the customer's identity: a valid reference contains only
// identifier characters and is rejected when it looks like personal data.
type OpaqueRef string

// ErrInvalidOpaqueRef reports a reference that is empty, malformed or looks
// like personal data. The message never includes the rejected value.
var ErrInvalidOpaqueRef = errors.New("invalid opaque reference")

// ParseOpaqueRef validates raw as an opaque customer reference. The value is
// not trimmed: surrounding whitespace is an error, not a silent change.
func ParseOpaqueRef(raw string) (OpaqueRef, error) {
	if len(raw) == 0 || len(raw) > maxOpaqueRefLength {
		return "", ErrInvalidOpaqueRef
	}
	digits, allDigits := 0, true
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			allDigits = false
		case c >= '0' && c <= '9':
			digits++
		case c == '-', c == '_', c == '.', c == ':':
			allDigits = false
		default:
			return "", ErrInvalidOpaqueRef
		}
	}
	// A UUID is a canonical opaque reference even when one of its groups is
	// a long run of digits.
	if uuidRe.MatchString(raw) {
		return OpaqueRef(raw), nil
	}
	// A long run of digits is a phone, document or account number, not an
	// opaque reference. UUIDs and prefixed identifiers keep letters or
	// separators and are accepted.
	if allDigits && digits >= 7 {
		return "", ErrInvalidOpaqueRef
	}
	if len(valuePIIKinds(raw)) > 0 {
		return "", ErrInvalidOpaqueRef
	}
	return OpaqueRef(raw), nil
}

// PIIKind classifies a possible personal-data match without exposing it.
type PIIKind string

const (
	PIIEmail       PIIKind = "email"
	PIIPhone       PIIKind = "phone"
	PIIBankAccount PIIKind = "iban"
	PIINationalID  PIIKind = "national_id"
	PIIDocument    PIIKind = "document"
)

// PIIFinding names the metadata field and the kind of possible personal data.
// Field is empty when the original field name is itself PII; it is never
// exported or logged in that case. Findings deliberately carry no value.
type PIIFinding struct {
	Field string
	Kind  PIIKind
}

var (
	emailRe      = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	dateRe       = regexp.MustCompile(`^\d{4}[-/]\d{1,2}[-/]\d{1,2}$`)
	numberRe     = regexp.MustCompile(`^-?\d+[.,]\d{1,2}$`)
	dniRe        = regexp.MustCompile(`\d{8}[ -]?[A-Z]`)
	nieRe        = regexp.MustCompile(`[XYZ]\d{7}[ -]?[A-Z]`)
	uuidRe       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	uuidSearchRe = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	ibanScanRe   = regexp.MustCompile(`[A-Z]{2}\d{2}[A-Z0-9]{11,32}`)
	ibanShapeRe  = regexp.MustCompile(`^[A-Z]{2}\d{2}[A-Z0-9]+$`)
	safeFieldRe  = regexp.MustCompile(`^[\p{L}0-9_.\-]{1,64}$`)
)

const dniLetters = "TRWAGMYFPDXBNJZSQVHLCKE"

var sensitiveFields = map[string]PIIKind{
	"email": PIIEmail, "mail": PIIEmail, "correo": PIIEmail,
	"correoelectronico": PIIEmail, "contactemail": PIIEmail,
	"phone": PIIPhone, "phonenumber": PIIPhone, "telephone": PIIPhone,
	"telefono": PIIPhone, "tel": PIIPhone, "mobile": PIIPhone,
	"mobilephone": PIIPhone, "cellphone": PIIPhone, "whatsapp": PIIPhone,
	"iban": PIIBankAccount, "bankaccount": PIIBankAccount,
	"document": PIIDocument, "documents": PIIDocument, "documento": PIIDocument,
	"documentos": PIIDocument, "passport": PIIDocument, "pasaporte": PIIDocument,
	"passportnumber": PIIDocument, "documentnumber": PIIDocument,
	"documentid": PIIDocument, "docnumber": PIIDocument,
	"dni": PIINationalID, "nie": PIINationalID, "ssn": PIINationalID,
	"nationalid": PIINationalID, "nationalidnumber": PIINationalID,
	"identification": PIIDocument, "identificationnumber": PIIDocument,
	"taxid": PIIDocument, "idnumber": PIIDocument, "license": PIIDocument,
}

// DetectPII scans metadata fields and values for possible personal data. It
// is a heuristic for warning mode: it never rejects the metadata and never
// mutates it. Results are deduplicated and sorted for deterministic logs.
func DetectPII(metadata map[string]string) []PIIFinding {
	if len(metadata) == 0 {
		return nil
	}
	fields := make([]string, 0, len(metadata))
	for field := range metadata {
		fields = append(fields, field)
	}
	sort.Strings(fields)

	var findings []PIIFinding
	seen := map[PIIFinding]bool{}
	add := func(field string, kind PIIKind) {
		finding := PIIFinding{Field: publicField(field), Kind: kind}
		if !seen[finding] {
			seen[finding] = true
			findings = append(findings, finding)
		}
	}
	for _, field := range fields {
		// A field name can itself be personal data (for example an email
		// used as a map key), so scan it even when the value is empty.
		for _, kind := range valuePIIKinds(field) {
			add(field, kind)
		}
		value := strings.TrimSpace(metadata[field])
		if value == "" {
			continue
		}
		if kind, ok := sensitiveFieldKind(field); ok {
			add(field, kind)
		}
		for _, kind := range valuePIIKinds(value) {
			add(field, kind)
		}
	}
	sort.Slice(findings, func(i, j int) bool {
		if findings[i].Field != findings[j].Field {
			return findings[i].Field < findings[j].Field
		}
		return findings[i].Kind < findings[j].Kind
	})
	return findings
}

// WarnPII reports possible personal data in metadata in warning mode: it logs
// one pii_suspected event per finding and returns them. It never returns an
// error, never mutates metadata and never logs a value, so the caller's
// operation continues. Field names are logged only when they are safe
// identifiers; otherwise the log says field_redacted instead.
func WarnPII(logger *slog.Logger, metadata map[string]string) []PIIFinding {
	if logger == nil {
		logger = slog.Default()
	}
	findings := DetectPII(metadata)
	for _, finding := range findings {
		attrs := []any{"kind", string(finding.Kind)}
		if finding.Field != "" {
			attrs = append(attrs, "field", finding.Field)
		} else {
			attrs = append(attrs, "field_redacted", true)
		}
		logger.Warn("pii_suspected", attrs...)
	}
	return findings
}

func publicField(field string) string {
	if safeFieldName(field) {
		return field
	}
	return ""
}

func sensitiveFieldKind(field string) (PIIKind, bool) {
	var normalized strings.Builder
	for _, r := range strings.ToLower(field) {
		switch r {
		case 'á', 'à', 'ä', 'â':
			r = 'a'
		case 'é', 'è', 'ë', 'ê':
			r = 'e'
		case 'í', 'ì', 'ï', 'î':
			r = 'i'
		case 'ó', 'ò', 'ö', 'ô':
			r = 'o'
		case 'ú', 'ù', 'ü', 'û':
			r = 'u'
		case 'ñ':
			r = 'n'
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			normalized.WriteRune(r)
		}
	}
	kind, ok := sensitiveFields[normalized.String()]
	return kind, ok
}

func valuePIIKinds(value string) []PIIKind {
	var kinds []PIIKind
	if emailRe.MatchString(value) {
		kinds = append(kinds, PIIEmail)
	}
	if containsValidIBAN(value) {
		kinds = append(kinds, PIIBankAccount)
	}
	if hasPhoneOutsideIBAN(value) {
		kinds = append(kinds, PIIPhone)
	}
	if looksLikeNationalID(value) {
		kinds = append(kinds, PIINationalID)
	}
	return kinds
}

// hasPhoneOutsideIBAN finds phone numbers in the value without mistaking the
// digit groups of an IBAN for a phone. UUIDs are masked, IBAN token ranges
// are masked exactly (not any IBAN-shaped window once a valid IBAN exists),
// and phones are checked inside tokens and across up to six tokens.
func hasPhoneOutsideIBAN(value string) bool {
	value = strings.ToUpper(maskUUIDs(value))
	if phoneFormatted(value) {
		return true
	}
	raw := strings.Fields(value)
	phoneTokens := make([]string, len(raw))
	ibanTokens := make([]string, len(raw))
	for i, token := range raw {
		phoneTokens[i] = strings.Trim(token, `()[]{}<>,;!?'"`)
		ibanTokens[i] = stripIBANLabel(strings.Trim(token, `()[]{}<>,;:!?'"`))
	}
	masked := make([]bool, len(raw))
	validFound := false
	for i := 0; i < len(ibanTokens); i++ {
		for j := i + 1; j <= len(ibanTokens); j++ {
			candidate := strings.Join(ibanTokens[i:j], "")
			if len(candidate) > 34 {
				break
			}
			if validIBAN(candidate) {
				for k := i; k < j; k++ {
					masked[k] = true
				}
				validFound = true
			}
		}
	}
	if !validFound {
		// No valid account number: mask IBAN-shaped windows so their digit
		// groups are not reported as phones, unless the window also contains
		// a token that is itself a phone (invalid IBAN next to a phone).
		for i := 0; i < len(ibanTokens); i++ {
			for j := i + 1; j <= len(ibanTokens); j++ {
				candidate := strings.Join(ibanTokens[i:j], "")
				if len(candidate) > 34 {
					break
				}
				if !ibanShapeRe.MatchString(candidate) {
					continue
				}
				hasPhoneToken := false
				for k := i; k < j; k++ {
					if intraTokenPhone(phoneTokens[k]) {
						hasPhoneToken = true
						break
					}
				}
				if hasPhoneToken {
					continue
				}
				for k := i; k < j; k++ {
					masked[k] = true
				}
			}
		}
	}
	for i := range phoneTokens {
		if masked[i] || phoneTokens[i] == "" {
			continue
		}
		if intraTokenPhone(phoneTokens[i]) {
			return true
		}
		for j := i + 1; j <= len(phoneTokens) && j-i <= 6; j++ {
			if masked[j-1] || phoneTokens[j-1] == "" {
				break
			}
			if phoneFormatted(strings.Join(phoneTokens[i:j], " ")) {
				return true
			}
		}
	}
	return false
}

func maskUUIDs(value string) string {
	return uuidSearchRe.ReplaceAllStringFunc(value, func(match string) string {
		return strings.Repeat(" ", len(match))
	})
}

func stripIBANLabel(token string) string {
	for _, separator := range []string{":", "=", "."} {
		if i := strings.LastIndex(token, separator); i >= 0 {
			token = token[i+1:]
		}
	}
	return token
}

func normalizedIBANTokens(value string) []string {
	tokens := strings.Fields(strings.ToUpper(value))
	kept := tokens[:0]
	for _, token := range tokens {
		token = stripIBANLabel(strings.Trim(token, `()[]{}<>,;:.!?'"`))
		if token != "" {
			kept = append(kept, token)
		}
	}
	return kept
}

// intraTokenPhone scans a token such as pedido42-5551234567, starting a
// candidate after any non-alphanumeric boundary.
func intraTokenPhone(token string) bool {
	for start := 0; start < len(token); start++ {
		c := token[start]
		if c != '+' && (c < '0' || c > '9') {
			continue
		}
		if start > 0 && isWordByte(token[start-1]) {
			continue
		}
		end := start
		for end < len(token) && phoneByte(token[end]) {
			end++
		}
		candidate := strings.TrimRight(token[start:end], " .-()")
		if phoneFormatted(candidate) {
			return true
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func phoneByte(b byte) bool {
	return (b >= '0' && b <= '9') || b == '+' || b == ' ' || b == '-' || b == '.' || b == '(' || b == ')'
}

func phoneFormatted(value string) bool {
	s := strings.TrimSpace(value)
	if s == "" || dateRe.MatchString(s) || numberRe.MatchString(s) {
		return false
	}
	digits := 0
	formatted := false
	for i, r := range s {
		switch {
		case unicode.IsDigit(r):
			digits++
		case r == '+' && i == 0:
			formatted = true
		case r == ' ' || r == '-' || r == '.' || r == '(' || r == ')':
			formatted = true
		default:
			return false
		}
	}
	if digits < 7 || digits > 15 {
		return false
	}
	// A bare number with eight or fewer digits is more likely an ID or a
	// date-like value than a phone; a leading + or separators mark an
	// international/formatted phone.
	return digits >= 9 || formatted
}

func looksLikeNationalID(value string) bool {
	s := strings.ToUpper(value)
	for _, loc := range dniRe.FindAllStringIndex(s, -1) {
		if !idBoundary(s, loc[0], loc[1]) {
			continue
		}
		match := s[loc[0]:loc[1]]
		if nationalIDChecksum(match[:8], match[len(match)-1:]) {
			return true
		}
	}
	for _, loc := range nieRe.FindAllStringIndex(s, -1) {
		if !idBoundary(s, loc[0], loc[1]) {
			continue
		}
		match := s[loc[0]:loc[1]]
		prefix := map[string]string{"X": "0", "Y": "1", "Z": "2"}[match[:1]]
		if nationalIDChecksum(prefix+match[1:8], match[len(match)-1:]) {
			return true
		}
	}
	return false
}

// idBoundary reports that a match starts and ends on a non-alphanumeric
// character. Underscore is a delimiter, so documento_12345678Z is detected.
func idBoundary(s string, start, end int) bool {
	if start > 0 {
		r, _ := utf8.DecodeLastRuneInString(s[:start])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	if end < len(s) {
		r, _ := utf8.DecodeRuneInString(s[end:])
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func nationalIDChecksum(digits, letter string) bool {
	number, err := strconv.Atoi(digits)
	return err == nil && len(letter) == 1 && letter[0] == dniLetters[number%23]
}

func containsValidIBAN(value string) bool {
	upper := strings.ToUpper(value)
	// Punctuation-delimited IBAN such as pago:ES91… or pago.ES91….
	for _, loc := range ibanScanRe.FindAllStringIndex(upper, -1) {
		if loc[0] > 0 {
			r, _ := utf8.DecodeLastRuneInString(upper[:loc[0]])
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				continue // Part of a longer word, not an IBAN boundary.
			}
		}
		candidate := upper[loc[0]:loc[1]]
		// A greedy match may absorb trailing letters (for example a currency
		// code without a space); test valid prefixes.
		for end := len(candidate); end >= 15; end-- {
			if validIBAN(candidate[:end]) {
				return true
			}
		}
	}
	// Whitespace-separated IBAN: try every consecutive token window after
	// trimming surrounding punctuation, dropping empty tokens and labels.
	tokens := normalizedIBANTokens(value)
	for i := 0; i < len(tokens); i++ {
		for j := i + 1; j <= len(tokens); j++ {
			candidate := strings.Join(tokens[i:j], "")
			if len(candidate) > 34 {
				break
			}
			if validIBAN(candidate) {
				return true
			}
		}
	}
	return false
}

func validIBAN(candidate string) bool {
	s := strings.ReplaceAll(candidate, " ", "")
	if len(s) < 15 || len(s) > 34 || !ibanShapeRe.MatchString(s) {
		return false
	}
	rearranged := s[4:] + s[:4]
	mod := 0
	for _, c := range rearranged {
		switch {
		case c >= '0' && c <= '9':
			mod = (mod*10 + int(c-'0')) % 97
		default:
			mod = (mod*100 + int(c-'A') + 10) % 97
		}
	}
	return mod == 1
}

func safeFieldName(field string) bool {
	return safeFieldRe.MatchString(field) &&
		!emailRe.MatchString(field) &&
		!hasPhoneOutsideIBAN(field) &&
		!containsValidIBAN(field) &&
		!looksLikeNationalID(field)
}
