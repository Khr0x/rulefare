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

	"github.com/Khr0x/rulefare/internal/money"
)

// maxOpaqueRefLength bounds a customer reference so it stays a compact
// identifier in requests and logs.
const maxOpaqueRefLength = 128

// maxPhoneNormalizeSteps bounds repeated suffix removal so adversarial nested
// suffixes cannot make DetectPII quadratic.
const maxPhoneNormalizeSteps = 32

// maxPhoneScanLength bounds one intra-token candidate. A formatted phone with
// up to 15 digits fits well below it; the cap keeps adversarial separator runs
// from making DetectPII quadratic.
const maxPhoneScanLength = 64

// maxIBANCurrencySuffix bounds the letters removed from a glued currency
// code, keeping IBAN window detection linear on long alphabetic runs.
const maxIBANCurrencySuffix = 4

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

const phoneLabelsPattern = `tel|telefono|teléfono|contacto|phone|movil|móvil|cel|whatsapp`

var (
	emailRe        = regexp.MustCompile("[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]+@(?:[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?\\.)+[A-Za-z]{2,}")
	dateRe         = regexp.MustCompile(`^\d{4}[-/]\d{1,2}[-/]\d{1,2}$`)
	dateSearchRe   = regexp.MustCompile(`\d{4}[-/]\d{1,2}[-/]\d{1,2}`)
	numberRe       = regexp.MustCompile(`^-?\d+[.,]\d{1,2}$`)
	dniRe          = regexp.MustCompile(`\d{8}[ -]?[A-Z]`)
	nieRe          = regexp.MustCompile(`[XYZ]\d{7}[ -]?[A-Z]`)
	uuidRe         = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	uuidSearchRe   = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	ibanScanRe     = regexp.MustCompile(`[A-Z]{2}\d{2}[A-Z0-9]{11,32}`)
	ibanShapeRe    = regexp.MustCompile(`^[A-Z]{2}\d{2}[A-Z0-9]+$`)
	ibanPrefixRe   = regexp.MustCompile(`^[A-Z]{2}\d{2}$`)
	colonSpaceRe   = regexp.MustCompile(`([:=])\s+`)
	labelDotRe     = regexp.MustCompile(`([A-Z])\.\s+`)
	labeledPhoneRe = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + phoneLabelsPattern + `)[.:=\s(\[]*(\+?\p{Nd}[\p{Nd}\s().-]{5,}\p{Nd})`)
	labelPrefixRe  = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + phoneLabelsPattern + `)[.:=\s(\[]*\p{Nd}{8,}$`)
	phoneLabelRe   = regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + phoneLabelsPattern + `)(?:$|[^\p{L}\p{N}])`)
	safeFieldRe    = regexp.MustCompile(`^[\p{L}0-9_.\-]{1,64}$`)
)

const dniLetters = "TRWAGMYFPDXBNJZSQVHLCKE"

// ibanLengths maps ISO country codes to their official IBAN length. The phone
// detector uses it to delimit an IBAN with an invalid checksum without
// swallowing a phone written next to it.
var ibanLengths = map[string]int{
	"AD": 24, "AE": 23, "AL": 28, "AT": 20, "AZ": 28,
	"BA": 20, "BE": 16, "BG": 22, "BH": 22, "BR": 29, "BY": 28,
	"CH": 21, "CR": 22, "CY": 28, "CZ": 24,
	"DE": 22, "DK": 18, "DO": 28,
	"EE": 20, "EG": 29, "ES": 24,
	"FI": 18, "FO": 18, "FR": 27,
	"GB": 22, "GE": 22, "GI": 23, "GL": 18, "GR": 27, "GT": 28,
	"HR": 21, "HU": 28,
	"IE": 22, "IL": 23, "IQ": 23, "IS": 26, "IT": 27,
	"JO": 30,
	"KW": 30, "KZ": 20,
	"LB": 28, "LC": 32, "LI": 21, "LT": 20, "LU": 20, "LV": 21,
	"MC": 27, "MD": 24, "ME": 22, "MK": 19, "MR": 27, "MT": 31, "MU": 30,
	"NL": 18, "NO": 15,
	"PK": 24, "PL": 28, "PS": 29, "PT": 25,
	"QA": 29,
	"RO": 24, "RS": 22,
	"SA": 24, "SC": 31, "SE": 24, "SI": 19, "SK": 24, "SM": 27, "ST": 25, "SV": 28,
	"TL": 23, "TN": 24, "TR": 26,
	"UA": 29,
	"VA": 22, "VG": 24,
	"XK": 20,
}

// ibanStructures maps each supported country to its official BBAN structure
// as count/class pairs: n is a digit, a a letter and c either. It lets the
// invalid-IBAN mask follow country formats with letter bank codes, such as
// GB's 4!a6!n8!n, without concatenating prose or a neighbouring phone.
var ibanStructures = map[string]string{
	"AD": "4n4n12c", "AE": "3n16n", "AL": "8n16c", "AT": "5n11n",
	"AZ": "4a20c",
	"BA": "3n3n8n2n", "BE": "3n7n2n", "BG": "4a4n2n8c", "BH": "4a14c",
	"BR": "8n5n10n1a1c", "BY": "4c4n16c",
	"CH": "5n12c", "CR": "4n14n", "CY": "3n5n16c", "CZ": "4n16n",
	"DE": "8n10n", "DK": "4n9n1n", "DO": "4c20n",
	"EE": "2n14n", "EG": "4n4n17n", "ES": "4n4n1n1n10n",
	"FI": "3n11n", "FO": "4n9n1n", "FR": "5n5n11c2n",
	"GB": "4a6n8n", "GE": "2a16n", "GI": "4a15c", "GL": "4n9n1n",
	"GR": "3n4n16c", "GT": "4c20c",
	"HR": "7n10n", "HU": "3n4n1n15n1n",
	"IE": "4a6n8n", "IL": "3n3n13n", "IQ": "4a3n12n", "IS": "4n2n6n10n",
	"IT": "1a5n5n12c",
	"JO": "4a4n18c",
	"KW": "4a22c", "KZ": "3n13c",
	"LB": "4n20c", "LC": "4a24c", "LI": "5n12c", "LT": "5n11n",
	"LU": "3n13c", "LV": "4a13c",
	"MC": "5n5n11c2n", "MD": "2c18c", "ME": "3n13n2n", "MK": "3n10c2n",
	"MR": "5n5n11n2n", "MT": "4a5n18c", "MU": "4a2n2n12n3n3a",
	"NL": "4a10n", "NO": "4n6n1n",
	"PK": "4a16c", "PL": "8n16n", "PS": "4a21c", "PT": "4n4n11n2n",
	"QA": "4a21c",
	"RO": "4a16c", "RS": "3n13n2n",
	"SA": "2n18c", "SC": "4a2n2n16n3a", "SE": "3n16n1n", "SI": "5n8n2n",
	"SK": "4n6n10n", "SM": "1a5n5n12c", "ST": "4n4n11n2n", "SV": "4a20n",
	"TL": "3n14n2n", "TN": "2n3n13n2n", "TR": "5n1n16c",
	"UA": "6n19c",
	"VA": "3n15n", "VG": "4a16n",
	"XK": "4n10n2n",
}

var sensitiveFields = map[string]PIIKind{
	"email": PIIEmail, "mail": PIIEmail, "correo": PIIEmail,
	"correoelectronico": PIIEmail, "contactemail": PIIEmail,
	"phone": PIIPhone, "phonenumber": PIIPhone, "telephone": PIIPhone,
	"telefono": PIIPhone, "tel": PIIPhone, "mobile": PIIPhone,
	"movil": PIIPhone, "mobilephone": PIIPhone, "cellphone": PIIPhone,
	"whatsapp": PIIPhone,
	"iban":     PIIBankAccount, "bankaccount": PIIBankAccount,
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
// mutates it. Results are deduplicated by original field and sorted for
// deterministic logs; PII field names are redacted in the returned findings.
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
		// Deduplicate by the original field: two different PII keys must
		// produce two warnings even though both are redacted in the output.
		key := PIIFinding{Field: field, Kind: kind}
		if seen[key] {
			return
		}
		seen[key] = true
		findings = append(findings, PIIFinding{Field: publicField(field), Kind: kind})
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
	if hasEmail(value) {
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
// digit groups of an IBAN for a phone. UUIDs are replaced by a neutral letter
// so their groups cannot form a candidate, valid IBANs are masked exactly,
// invalid IBANs are masked up to their country structure, and phones are
// checked inside tokens and across up to six tokens.
func hasPhoneOutsideIBAN(value string) bool {
	value = maskUUIDs(strings.ToUpper(value))
	// Mask emails before tokenization so an email local part is not scanned as
	// a phone; email detection runs separately in valuePIIKinds.
	value = maskEmails(value)
	value = colonSpaceRe.ReplaceAllString(value, "$1")
	value = labelDotRe.ReplaceAllString(value, "${1}.")
	if hasLabeledPhone(value) {
		return true
	}
	if phoneFormatted(value) {
		return true
	}
	raw := strings.Fields(value)
	var ibanTokens []string
	var ibanIndexes []int
	maskable := make([]bool, len(raw))
	for i := range maskable {
		maskable[i] = true
	}
	for i, token := range raw {
		trimmed := strings.Trim(token, `()[]{}<>,;:!?'".`)
		prefixMaskable := true
		if sep := strings.LastIndexAny(trimmed, ":=.-_"); sep > 0 {
			prefixMaskable = !strings.ContainsAny(trimmed[:sep], "0123456789")
		}
		for _, part := range splitIBANTokens(trimmed) {
			if part == "" {
				continue
			}
			ibanTokens = append(ibanTokens, part)
			ibanIndexes = append(ibanIndexes, i)
			if part != trimmed && !prefixMaskable {
				maskable[i] = false
			}
		}
	}
	windows := validIBANWindows(ibanTokens)
	validGroups := validIBANGroupIndexes(windows, ibanIndexes)
	inWindow := make([]bool, len(ibanTokens))
	for _, window := range windows {
		for k := window[0]; k < window[1]; k++ {
			inWindow[k] = true
		}
	}
	type rawIBANPart struct {
		text     string
		inWindow bool
	}
	partsByRaw := make([][]rawIBANPart, len(raw))
	for k, idx := range ibanIndexes {
		partsByRaw[idx] = append(partsByRaw[idx], rawIBANPart{ibanTokens[k], inWindow[k]})
	}
	for i := range raw {
		if len(partsByRaw[i]) == 0 {
			continue
		}
		allWindowOrLetters := true
		for _, part := range partsByRaw[i] {
			if part.inWindow {
				continue
			}
			if strings.IndexFunc(part.text, unicode.IsDigit) >= 0 {
				allWindowOrLetters = false
				break
			}
		}
		if allWindowOrLetters {
			maskable[i] = true
		}
	}
	var phoneTokens []string
	var phoneIndexes []int
	windowEnds := make([]bool, len(raw))
	for _, window := range windows {
		start, end := ibanIndexes[window[0]], ibanIndexes[window[1]-1]
		if start < end {
			windowEnds[end] = true
		}
	}
	for i, token := range raw {
		// A window spanning several raw tokens must separate the candidates
		// before it from those after it, even when they land in other tokens.
		if windowEnds[i] {
			phoneTokens = append(phoneTokens, "")
			phoneIndexes = append(phoneIndexes, i)
		}
		if !validGroups[i] {
			for _, part := range splitPhoneParts(token, false) {
				part = phoneToken(part)
				if part != "" {
					phoneTokens = append(phoneTokens, part)
					phoneIndexes = append(phoneIndexes, i)
				}
			}
			continue
		}
		// A token that contains a valid IBAN window contributes only its
		// contiguous non-window groups, in original order, so a phone glued
		// before or after the account can join a neighbouring group.
		var group []string
		sideCandidate := false
		afterWindow := false
		flush := func() {
			if len(group) == 0 {
				return
			}
			joined := strings.Join(group, "-")
			group = nil
			if dateRe.MatchString(joined) {
				return
			}
			p := phoneToken(joined)
			digits := 0
			for _, r := range p {
				if unicode.IsDigit(r) {
					digits++
				}
			}
			if p == "" || digits == 0 {
				return
			}
			if digits > 15 && !leadingPhoneBeforeDate(p) {
				return
			}
			// Do not join fragments from opposite sides of the account.
			if afterWindow && sideCandidate {
				phoneTokens = append(phoneTokens, "")
				phoneIndexes = append(phoneIndexes, i)
			}
			phoneTokens = append(phoneTokens, p)
			phoneIndexes = append(phoneIndexes, i)
			maskable[i] = false
			sideCandidate = true
		}
		for _, part := range partsByRaw[i] {
			if part.inWindow {
				flush()
				afterWindow = true
				continue
			}
			group = append(group, part.text)
		}
		flush()
	}
	masked := make([]bool, len(raw))
	maskValidIBANs(windows, ibanIndexes, maskable, masked)
	maskInvalidIBANsByLength(ibanTokens, ibanIndexes, maskable, masked)
	for i := range phoneTokens {
		if masked[phoneIndexes[i]] || phoneTokens[i] == "" {
			continue
		}
		if intraTokenPhone(phoneTokens[i]) {
			return true
		}
		for j := i + 1; j <= len(phoneTokens) && j-i <= 6; j++ {
			if masked[phoneIndexes[j-1]] || phoneTokens[j-1] == "" {
				break
			}
			if phoneFormatted(strings.Join(phoneTokens[i:j], " ")) {
				return true
			}
		}
	}
	return false
}

// phoneToken trims surrounding punctuation, removes a glued label such as
// Tel: or telefono= when the label has letters, and drops a trailing
// currency-like suffix such as ".MXN" so a phone followed by a currency can
// still be checked. Dots and dashes inside a phone are kept.
// splitPhoneParts separates glued labels, extensions and a dotted country
// code or label from a phone token. A dot is a separator before a plus sign
// or a letter; formatted phones such as 555.123.4567 stay together.
func splitPhoneParts(token string, allowFormatted bool) []string {
	var parts []string
	start := 0
	digits := 0
	dots := 0
	for i := 0; i < len(token); i++ {
		c := token[i]
		sep := c == ':' || c == '='
		if c == '.' && i+1 < len(token) {
			r, _ := utf8.DecodeRuneInString(token[i+1:])
			sep = r == '+' || unicode.IsLetter(r)
			if unicode.IsDigit(r) {
				sep = hasLabelPrefix(token[:i])
				if !sep && digits > 0 && (allowFormatted || dots == 0) {
					suffixDigits, suffixDot := phoneDigitRun(token[i+1:])
					sep = suffixDigits >= 8 && suffixDigits <= 15 && (!suffixDot || allowFormatted)
				}
			}
		}
		if sep {
			if i > start {
				parts = append(parts, token[start:i])
			}
			start = i + 1
		}
		if c == '.' {
			dots++
		}
		if c >= '0' && c <= '9' {
			digits++
		}
	}
	if start < len(token) {
		parts = append(parts, token[start:])
	}
	return parts
}

// phoneDigitRun counts digits in a phone-formatted run and reports whether it
// contains an internal dot.
func phoneDigitRun(s string) (digits int, internalDot bool) {
	runes := 0
	dotPending := false
	for len(s) > 0 && runes < maxPhoneScanLength {
		r, size := utf8.DecodeRuneInString(s)
		if !phoneRune(r) {
			break
		}
		if unicode.IsDigit(r) {
			digits++
			if dotPending {
				internalDot = true
			}
			dotPending = false
		} else if r == '.' {
			dotPending = true
		}
		s = s[size:]
		runes++
	}
	return digits, internalDot
}

// validIBANWindows returns the token ranges that form a valid IBAN.
func validIBANWindows(tokens []string) [][2]int {
	var windows [][2]int
	for i := 0; i < len(tokens); i++ {
		var candidate strings.Builder
		length, digits, trailing := 0, 0, 0
		for j := i; j < len(tokens); j++ {
			token := tokens[j]
			candidate.WriteString(token)
			length += len(token)
			tokenDigits := 0
			for k := 0; k < len(token); k++ {
				if token[k] >= '0' && token[k] <= '9' {
					tokenDigits++
				}
			}
			digits += tokenDigits
			if tokenDigits == 0 {
				trailing += len(token)
			} else {
				trailing = trailingLetters(token)
			}
			trim := trailing
			if trim > maxIBANCurrencySuffix {
				trim = maxIBANCurrencySuffix
			}
			if length-trim > 34 || (length > 34 && (digits == 0 || trailing < 2)) {
				break
			}
			if validIBANOrCurrency(candidate.String()) {
				windows = append(windows, [2]int{i, j + 1})
			}
		}
	}
	return windows
}

// validIBANOrCurrency accepts a valid IBAN, optionally with a currency-like
// suffix glued to its last group (…1332EUR or …001MUREUR). All the trailing
// letters are letters of the IBAN, so the suffix length is found by testing.
func validIBANOrCurrency(candidate string) bool {
	if validIBAN(candidate) {
		return true
	}
	trailing := trailingLetters(candidate)
	if trailing > maxIBANCurrencySuffix {
		trailing = maxIBANCurrencySuffix
	}
	for remove := 2; remove <= trailing; remove++ {
		end := len(candidate) - remove
		if end < 1 {
			continue
		}
		if validIBAN(candidate[:end]) {
			return true
		}
	}
	return false
}

func trailingLetters(value string) int {
	i := len(value)
	for i > 0 && value[i-1] >= 'A' && value[i-1] <= 'Z' {
		i--
	}
	return len(value) - i
}

// validIBANGroupIndexes maps the raw token positions covered by any window.
func validIBANGroupIndexes(windows [][2]int, indexes []int) map[int]bool {
	groups := map[int]bool{}
	for _, window := range windows {
		for k := window[0]; k < window[1]; k++ {
			groups[indexes[k]] = true
		}
	}
	return groups
}

// hasLabelPrefix bounds the prefix examined for a phone label, keeping the
// dotted-suffix check linear on long tokens.
func hasLabelPrefix(prefix string) bool {
	if len(prefix) > 64 {
		prefix = prefix[len(prefix)-64:]
	}
	return labelPrefixRe.MatchString(prefix)
}

func phoneToken(token string) string {
	token = strings.Trim(token, `()[]{}<>,;!?'".`)
	for steps := 0; steps < maxPhoneNormalizeSteps; steps++ {
		before := token
		token = strings.TrimRight(token, `()[]{}<>,;!?'".-`)
		token = trimCurrencySuffix(token)
		token = trimGluedCurrency(token)
		token = trimExtSuffix(token)
		token = trimXExtension(token)
		token = trimIBANDotSuffix(token)
		if token == before {
			break
		}
	}
	return token
}

// trimExtSuffix removes a trailing extension written as ext123, even when
// another label follows the digits.
func trimExtSuffix(token string) string {
	i := strings.LastIndex(token, "EXT")
	if i <= 0 || i+3 >= len(token) {
		return token
	}
	next, _ := utf8.DecodeRuneInString(token[i+3:])
	if !unicode.IsDigit(next) {
		return token
	}
	return token[:i]
}

// trimIBANDotSuffix removes an IBAN joined with a dot, so 3101.ES91… can
// still join the previous phone group.
func trimIBANDotSuffix(token string) string {
	i := strings.LastIndexByte(token, '.')
	if i <= 0 || i+1+4 > len(token) || !ibanPrefixRe.MatchString(token[i+1:i+5]) {
		return token
	}
	return token[:i]
}

// trimXExtension removes a trailing extension written as x123, so
// 22123456x123 is still recognized as an eight-digit local phone.
func trimXExtension(token string) string {
	for i, r := range token {
		if r != 'X' || i == 0 {
			continue
		}
		prev, _ := utf8.DecodeLastRuneInString(token[:i])
		next, _ := utf8.DecodeRuneInString(token[i+1:])
		if unicode.IsDigit(prev) && unicode.IsDigit(next) {
			return token[:i]
		}
	}
	return token
}

// trimGluedCurrency removes a recognized ISO 4217 currency code written
// directly after the digits (5551234567MXN). An unknown alphabetic suffix is
// only treated as a currency-like suffix on a bare phone (5551234567ABC), a
// labeled phone (contacto_22123456ABC) or an explicit international phone
// (aviso-+525551234567ABC), so prefixed references such as
// pedido-1234567890SKU and pedido42-1234567890SKU, and one-letter extension
// markers such as pedido-5551234567X, are preserved.
func trimGluedCurrency(token string) string {
	i := len(token)
	for i > 0 && token[i-1] >= 'A' && token[i-1] <= 'Z' {
		i--
	}
	if i == 0 || len(token)-i < 2 {
		return token
	}
	prev, _ := utf8.DecodeLastRuneInString(token[:i])
	if !unicode.IsDigit(prev) {
		return token
	}
	if suffix := token[i:]; !money.IsCurrency(suffix) && !gluedSuffixTrimmable(token[:i]) {
		return token
	}
	return token[:i]
}

// gluedSuffixTrimmable reports whether an unknown alphabetic suffix belongs to
// a phone rather than a prefixed reference. A bare phone has no letters before
// the digits; a labeled phone has a label such as contacto_ before them; and an
// explicit international phone has a plus sign in the same contiguous phone run.
// Digits in an alphanumeric reference prefix do not make its suffix a currency.
func gluedSuffixTrimmable(prefix string) bool {
	if !strings.ContainsFunc(prefix, unicode.IsLetter) {
		return true
	}
	if hasTrailingPhonePlus(prefix) {
		return true
	}
	return hasLabelPrefix(prefix) || phoneLabelRe.MatchString(prefix)
}

// hasTrailingPhonePlus reports whether the contiguous phone-like run at the end
// of prefix contains a plus sign, so a plus elsewhere in the value does not
// authorize trimming the suffix.
func hasTrailingPhonePlus(prefix string) bool {
	for i := len(prefix); i > 0; {
		r, size := utf8.DecodeLastRuneInString(prefix[:i])
		if r == '+' {
			return true
		}
		if !phoneRune(r) {
			return false
		}
		i -= size
	}
	return false
}

// trimCurrencySuffix removes a trailing currency-like suffix after the last
// dot or dash (two or more letters). Amounts keep their decimal separator.
func trimCurrencySuffix(token string) string {
	i := strings.LastIndexAny(token, ".-")
	if i <= 0 || i+1 >= len(token) {
		return token
	}
	suffix := token[i+1:]
	if len(suffix) < 2 {
		return token
	}
	for j := 0; j < len(suffix); j++ {
		if suffix[j] < 'A' || suffix[j] > 'Z' {
			return token
		}
	}
	return token[:i]
}

// splitIBANTokens separates an IBAN from a glued label or a phone group.
// Colons, equals signs, underscores and dots are separators in metadata, not
// IBAN characters.
func splitIBANTokens(token string) []string {
	return strings.FieldsFunc(token, func(r rune) bool {
		return r == ':' || r == '=' || r == '.' || r == '-' || r == '_'
	})
}

// hasLabeledPhone accepts a phone explicitly introduced by a label even when
// arbitrary text follows the digits (tel.22123456nota).
func hasLabeledPhone(value string) bool {
	for _, match := range labeledPhoneRe.FindAllStringSubmatch(value, -1) {
		if labeledPhoneWindow(match[1]) {
			return true
		}
	}
	return false
}

// labeledPhoneWindow finds a phone-length window inside a labeled capture so
// a following date does not make the whole candidate exceed 15 digits.
func labeledPhoneWindow(s string) bool {
	tokens := strings.Fields(s)
	for i := 0; i < len(tokens); i++ {
		for j := i + 1; j <= len(tokens) && j-i <= 6; j++ {
			if phoneFormatted(strings.Join(tokens[i:j], " ")) {
				return true
			}
		}
	}
	return false
}

func maskUUIDs(value string) string {
	// Use a neutral letter that is not the x-extension marker, so a UUID
	// replaced inside a numeric run does not become "number x digits".
	return uuidSearchRe.ReplaceAllString(value, "Z")
}

// emailMatchEnds reports whether an email match ends at a mailbox boundary.
// A dot continues the domain only when another label follows it.
func emailMatchEnds(value string, end int) bool {
	if end >= len(value) {
		return true
	}
	r, _ := utf8.DecodeRuneInString(value[end:])
	if r == '.' {
		rest := value[end:]
		i := 0
		for i < len(rest) && rest[i] == '.' {
			i++
		}
		if i == len(rest) {
			return true
		}
		r, _ = utf8.DecodeRuneInString(rest[i:])
		return !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '@')
	}
	return r != '-' && r != '_' && r != '@' && !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func hasEmail(value string) bool {
	for _, loc := range emailRe.FindAllStringIndex(value, -1) {
		if emailMatchEnds(value, loc[1]) {
			return true
		}
	}
	return false
}

func maskEmails(value string) string {
	matches := emailRe.FindAllStringIndex(value, -1)
	var masked strings.Builder
	last := 0
	found := false
	for _, loc := range matches {
		if !emailMatchEnds(value, loc[1]) {
			continue
		}
		if !found {
			masked.Grow(len(value))
			found = true
		}
		masked.WriteString(value[last:loc[0]])
		masked.WriteByte('Z')
		last = loc[1]
	}
	if !found {
		return value
	}
	masked.WriteString(value[last:])
	return masked.String()
}

func maskValidIBANs(windows [][2]int, indexes []int, maskable, masked []bool) {
	for _, window := range windows {
		for k := window[0]; k < window[1]; k++ {
			if maskable[indexes[k]] {
				masked[indexes[k]] = true
			}
		}
	}
}

// maskInvalidIBANsByLength masks an IBAN-shaped sequence whose checksum does
// not validate, using the official structure of its country. It stops at the
// exact account length so a neighbouring phone is not hidden, and it follows
// letter bank codes such as GB's WEST without concatenating prose.
func maskInvalidIBANsByLength(tokens []string, indexes []int, maskable, masked []bool) {
	for i := 0; i < len(tokens); i++ {
		token := tokens[i]
		if len(token) < 4 || !ibanPrefixRe.MatchString(token[:4]) {
			continue
		}
		country := token[:2]
		length, ok := ibanLengths[country]
		if !ok {
			continue
		}
		joined := ""
		for j := i; j < len(tokens); j++ {
			joined += tokens[j]
			if len(joined) > length {
				break
			}
			if !ibanBBANMatches(country, joined[4:], len(joined) < length) {
				break
			}
			if len(joined) < length {
				continue
			}
			if ibanShapeRe.MatchString(joined) && !validIBAN(joined) {
				for k := i; k <= j; k++ {
					if maskable[indexes[k]] {
						masked[indexes[k]] = true
					}
				}
			}
			break
		}
	}
}

// ibanBBANMatches reports whether bban follows the country structure. A
// partial BBAN may end in the middle of a structure segment so tokens can be
// appended one at a time.
func ibanBBANMatches(country, bban string, partial bool) bool {
	structure, ok := ibanStructures[country]
	if !ok {
		return false
	}
	pos := 0
	for i := 0; i < len(structure); {
		start := i
		for i < len(structure) && structure[i] >= '0' && structure[i] <= '9' {
			i++
		}
		if start == i || i == len(structure) {
			return false
		}
		count := 0
		for _, c := range structure[start:i] {
			count = count*10 + int(c-'0')
		}
		class := structure[i]
		i++
		remaining := len(bban) - pos
		if remaining < count {
			return partial && ibanBBANRunMatches(bban[pos:], class)
		}
		if !ibanBBANRunMatches(bban[pos:pos+count], class) {
			return false
		}
		pos += count
	}
	return pos == len(bban)
}

func ibanBBANRunMatches(run string, class byte) bool {
	for i := 0; i < len(run); i++ {
		c := run[i]
		switch class {
		case 'n':
			if c < '0' || c > '9' {
				return false
			}
		case 'a':
			if c < 'A' || c > 'Z' {
				return false
			}
		case 'c':
			if (c < '0' || c > '9') && (c < 'A' || c > 'Z') {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func normalizedIBANTokens(value string) []string {
	tokens := strings.Fields(strings.ToUpper(value))
	var kept []string
	for _, token := range tokens {
		token = strings.Trim(token, `()[]{}<>,;:.!?'"`)
		for _, part := range splitIBANTokens(token) {
			if part != "" {
				kept = append(kept, part)
			}
		}
	}
	return kept
}

// intraTokenPhone scans a token such as pedido42-5551234567, starting a
// candidate after any non-alphanumeric boundary and requiring one on the
// right too, so pedido-5551234567X is an alphanumeric reference, not a phone.
// A plus sign starts a candidate even when glued to a label (Tel+6903101).
// It works on runes so Unicode digits are recognized too.
func intraTokenPhone(token string) bool {
	if leadingPhoneBeforeDate(token) {
		return true
	}
	return scanTokenPhone(token)
}

// scanTokenPhone scans one token without the date-prefix special case.
func scanTokenPhone(token string) bool {
	for start := 0; start < len(token); {
		r, size := utf8.DecodeRuneInString(token[start:])
		if r != '+' && !unicode.IsDigit(r) {
			start += size
			continue
		}
		if start > 0 {
			prev, _ := utf8.DecodeLastRuneInString(token[:start])
			if unicode.IsDigit(prev) || (unicode.IsLetter(prev) && r != '+') {
				start += size
				continue
			}
		}
		end := start
		digits := 0
		runes := 0
		for end < len(token) {
			r2, runeSize := utf8.DecodeRuneInString(token[end:])
			if !phoneRune(r2) {
				break
			}
			if unicode.IsDigit(r2) {
				digits++
			}
			end += runeSize
			runes++
		}
		// A formatted run with too many digits is one overlong number, not
		// several phones starting at each separator.
		if digits > 15 || runes > maxPhoneScanLength {
			start = end
			continue
		}
		candidate := strings.TrimRight(token[start:end], " .-()")
		candidateEnd := start + len(candidate)
		if candidateEnd < len(token) {
			next, _ := utf8.DecodeRuneInString(token[candidateEnd:])
			if unicode.IsLetter(next) || unicode.IsDigit(next) {
				start += size
				continue
			}
		}
		if phoneFormatted(candidate) {
			return true
		}
		start += size
	}
	return false
}

// leadingPhoneBeforeDate accepts a phone followed by a date glued with a
// dash, which would otherwise form an overlong numeric run. The date may be
// followed by a reference suffix; the prefix before it is scanned with the
// normal token limits instead of validating the whole key.
func leadingPhoneBeforeDate(token string) bool {
	for _, loc := range dateSearchRe.FindAllStringIndex(token, -1) {
		start := loc[0]
		if start == 0 || token[start-1] != '-' {
			continue
		}
		if end := loc[1]; end < len(token) {
			r, _ := utf8.DecodeRuneInString(token[end:])
			if unicode.IsDigit(r) {
				continue
			}
		}
		if scanTokenPhone(tailRunes(token[:start-1], maxPhoneScanLength)) {
			return true
		}
	}
	return false
}

// tailRunes returns at most limit trailing runes, keeping the date-prefix
// check linear on long metadata values.
func tailRunes(value string, limit int) string {
	start := len(value)
	for start > 0 && len(value)-start < limit {
		_, size := utf8.DecodeLastRuneInString(value[:start])
		start -= size
	}
	return value[start:]
}

func phoneRune(r rune) bool {
	return unicode.IsDigit(r) || r == '+' || r == ' ' || r == '-' || r == '.' || r == '(' || r == ')'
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
	// A bare number with fewer than eight digits is more likely an ID or a
	// date-like value than a phone; a leading + or separators mark an
	// international/formatted phone. Eight digits covers compact local
	// numbers such as Mexico City.
	return digits >= 8 || formatted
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
	return len(validIBANWindows(tokens)) > 0
}

func validIBAN(candidate string) bool {
	s := strings.ReplaceAll(candidate, " ", "")
	if len(s) < 15 || len(s) > 34 || !ibanShapeRe.MatchString(s) {
		return false
	}
	// A checksum can collide when a phone is appended to a valid IBAN; the
	// official country length keeps the account boundary unambiguous.
	if length, ok := ibanLengths[s[:2]]; ok && len(s) != length {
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
		!hasEmail(field) &&
		!hasPhoneOutsideIBAN(field) &&
		!containsValidIBAN(field) &&
		!looksLikeNationalID(field)
}
