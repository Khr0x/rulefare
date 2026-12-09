package tenancy

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestParseOpaqueRef(t *testing.T) {
	valid := []string{
		"cus_01H8XYZABCDEF",
		"550e8400-e29b-41d4-a716-446655440000",
		"550e8400-e29b-41d4-a8ab-123456789012",
		"booking:42",
		"A",
		"pedido-5551234567X",
		"pedido-1234567890SKU",
		"pedido42-1234567890SKU",
		"pedido_1234-5678-9012-3456",
		"1234.5678.90123456",
		"pedido-1234.5678.90123456",
		"ORD1TEL22123456",
		"ORDATEL22123456",
		strings.Repeat("a", maxOpaqueRefLength),
	}
	for _, raw := range valid {
		ref, err := ParseOpaqueRef(raw)
		if err != nil || string(ref) != raw {
			t.Errorf("ParseOpaqueRef(%q) = %q, %v; want it accepted", raw, ref, err)
		}
	}

	invalid := []string{
		"",
		"cus 123",
		"cus_123\n",
		"ana@example.com",
		"+52 55 1234 5678",
		"5551234567",
		"12345678Z",
		"12345678-Z",
		"documento_12345678Z",
		"pedido42_5551234567",
		"pedido42-5551234567",
		"555.123.4567.MXN",
		"tel:5551234567:ext",
		"contacto_22123456",
		"22123456x123",
		"5551234567-2026-12-08",
		"5551234567MXN",
		"5551234567ABC",
		"contacto_22123456ABC",
		"contacto_interno_22123456ABC",
		"aviso-+525551234567ABC",
		"pedido_5551234567-2026-12-08",
		"pedido_5551234567-2026-12-08_rev",
		"pedido123456-5551234567-2026-12-08_rev",
		"22123456x123.",
		"22123456x123...",
		"22123456x123...MXN",
		"22123456x123.-",
		"22123456x123-MXN",
		"22123456x123,-",
		"22123456x123:ext",
		"22123456x123.ext123",
		"22123456x123ext123",
		"tel.22123456.12",
		"tel:22123456.12",
		"22123456ext123",
		"tel.22123456ext123nota",
		"tel.22123456nota",
		"nota_tel.22123456nota",
		"nota-tel.22123456nota",
		"tel22123456",
		"contacto_22123456:ext123",
		"ES9121000418450200051332",
		"ES91-2100-0418-4502-0005-1332",
		"pago_ES91-2100-0418-4502-0005-1332",
		"pago_ES91-2100-0418-4502-0005-1332EUR",
		"LC82-TEST-0000-0000-0000-0000-0000-0001EUR",
		"MU65-TEST-0102-1111-1111-1111-001M-UREUR",
		"LC56-TEST-0000-0000-0000-0000-0000-00ABEUR",
		strings.Repeat("a", maxOpaqueRefLength+1),
	}
	for _, raw := range invalid {
		ref, err := ParseOpaqueRef(raw)
		if !errors.Is(err, ErrInvalidOpaqueRef) || ref != "" {
			t.Errorf("ParseOpaqueRef(%q) = %q, %v; want ErrInvalidOpaqueRef", raw, ref, err)
		}
		if err != nil && strings.Contains(err.Error(), raw) && raw != "" {
			t.Errorf("ParseOpaqueRef(%q) leaks the rejected value in %q", raw, err)
		}
	}
}

func TestDetectPIIByFieldAndValue(t *testing.T) {
	metadata := map[string]string{
		"contact_phone": "+52 55 1234 5678",
		"customer_ref":  "cus_01H8XYZABCDEF",
		"document":      "X1234567",
		"email":         "ana+tag@example.com",
		"iban":          "ES91 2100 0418 4502 0005 1332",
		"national_id":   "12345678Z",
		"note":          "sin datos",
	}
	want := []PIIFinding{
		{Field: "contact_phone", Kind: PIIPhone},
		{Field: "document", Kind: PIIDocument},
		{Field: "email", Kind: PIIEmail},
		{Field: "iban", Kind: PIIBankAccount},
		{Field: "national_id", Kind: PIINationalID},
	}
	before := maps.Clone(metadata)
	if got := DetectPII(metadata); !slices.Equal(got, want) {
		t.Fatalf("DetectPII() = %v, want %v", got, want)
	}
	if !maps.Equal(metadata, before) {
		t.Fatal("DetectPII mutated the metadata")
	}
	if got := DetectPII(nil); len(got) != 0 {
		t.Fatalf("DetectPII(nil) = %v, want none", got)
	}
}

func TestIBANStructuresMatchLengths(t *testing.T) {
	for country, length := range ibanLengths {
		structure, ok := ibanStructures[country]
		if !ok {
			t.Fatalf("missing BBAN structure for %s", country)
		}
		total := 4 // country code and check digits
		for i := 0; i < len(structure); {
			start := i
			for i < len(structure) && structure[i] >= '0' && structure[i] <= '9' {
				i++
			}
			count, err := strconv.Atoi(structure[start:i])
			if err != nil || i == len(structure) {
				t.Fatalf("invalid BBAN structure %q for %s", structure, country)
			}
			total += count
			i++
		}
		if total != length {
			t.Fatalf("BBAN structure %q for %s totals %d, want %d", structure, country, total, length)
		}
	}
}

func TestDetectPIIValueHeuristics(t *testing.T) {
	for _, tt := range []struct {
		name  string
		value string
		want  []PIIKind
	}{
		{name: "email", value: "ana@example.com", want: []PIIKind{PIIEmail}},
		{name: "email with trailing sentence dot", value: "Contacto ana@example.com.", want: []PIIKind{PIIEmail}},
		{name: "email with trailing ellipsis", value: "Contacto ana@example.com...", want: []PIIKind{PIIEmail}},
		{name: "email with phone-like plus tag", value: "ana+6903101@example.com", want: []PIIKind{PIIEmail}},
		{name: "email with phone-like tag", value: "ana+525551234567@example.com", want: []PIIKind{PIIEmail}},
		{name: "email with dotted phone-like tag", value: "ana+6903101.info@example.com", want: []PIIKind{PIIEmail}},
		{name: "email with phone-like bang tag", value: "ana+6903101!ventas@example.com", want: []PIIKind{PIIEmail}},
		{name: "email with phone-like apostrophe tag", value: "ana+6903101'ventas@example.com", want: []PIIKind{PIIEmail}},
		{name: "url with phone and email", value: "https://example.org/?phone=+6903101&email=ana@example.com", want: []PIIKind{PIIEmail, PIIPhone}},
		{name: "phone e164", value: "+52 55 1234 5678", want: []PIIKind{PIIPhone}},
		{name: "phone formatted", value: "(555) 123-4567", want: []PIIKind{PIIPhone}},
		{name: "phone plain", value: "5551234567", want: []PIIKind{PIIPhone}},
		{name: "phone local compact", value: "22123456", want: []PIIKind{PIIPhone}},
		{name: "phone local compact after label", value: "contacto_22123456", want: []PIIKind{PIIPhone}},
		{name: "phone compact international", value: "+6903101", want: []PIIKind{PIIPhone}},
		{name: "phone in a note", value: "Llamar al +52 55 1234 5678, gracias", want: []PIIKind{PIIPhone}},
		{name: "two phones separated by dot and space", value: "Llamar al 22123456. 555.123.4567", want: []PIIKind{PIIPhone}},
		{name: "phone with dots in a note", value: "Llamar al 555.123.4567", want: []PIIKind{PIIPhone}},
		{name: "phone with dots and currency suffix in a note", value: "Llamar al 555 123 4567.MXN", want: []PIIKind{PIIPhone}},
		{name: "phone after letters", value: "pedido42-5551234567", want: []PIIKind{PIIPhone}},
		{name: "phone with glued label", value: "Tel:+690 3101", want: []PIIKind{PIIPhone}},
		{name: "phone with glued label and country code", value: "Tel:+52 55 1234 5678", want: []PIIKind{PIIPhone}},
		{name: "phone before currency suffix", value: "555.123.4567.MXN", want: []PIIKind{PIIPhone}},
		{name: "phone with label and extension", value: "tel:5551234567:ext", want: []PIIKind{PIIPhone}},
		{name: "phone with label and split extension", value: "Tel:+690 3101:ext", want: []PIIKind{PIIPhone}},
		{name: "phone with numeric extension", value: "Tel:+690 3101:ext123", want: []PIIKind{PIIPhone}},
		{name: "phone with numeric-only extension", value: "Tel:+690 3101:123", want: []PIIKind{PIIPhone}},
		{name: "phone with numeric extension and trailing dot", value: "Tel:+690 3101:ext123.", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension", value: "22123456x123", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and trailing dot", value: "22123456x123.", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and mixed punctuation", value: "22123456x123,.", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and dash punctuation", value: "22123456x123.-", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and hyphen currency", value: "22123456x123-MXN", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and comma dash punctuation", value: "22123456x123,-", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension before label", value: "22123456x123:ext", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension before dotted label", value: "22123456x123.ext123", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and glued label", value: "22123456x123ext123", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and dotted accented label", value: "22123456x123.éxt123", want: []PIIKind{PIIPhone}},
		{name: "phone with dotted numeric extension", value: "tel.22123456.12", want: []PIIKind{PIIPhone}},
		{name: "phone with colon label and dotted numeric extension", value: "tel:22123456.12", want: []PIIKind{PIIPhone}},
		{name: "phone with spaced label and dotted numeric extension", value: "tel: 22123456.12", want: []PIIKind{PIIPhone}},
		{name: "phone with dotted spaced label and dotted numeric extension", value: "tel. 22123456.12", want: []PIIKind{PIIPhone}},
		{name: "phone with plain extension", value: "22123456ext123", want: []PIIKind{PIIPhone}},
		{name: "phone with plain extension and glued label", value: "tel.22123456ext123nota", want: []PIIKind{PIIPhone}},
		{name: "phone with label and glued word", value: "tel.22123456nota", want: []PIIKind{PIIPhone}},
		{name: "phone with label and glued extension letters", value: "tel.22123456extABC", want: []PIIKind{PIIPhone}},
		{name: "phone with glued label and no separator", value: "tel22123456", want: []PIIKind{PIIPhone}},
		{name: "phone with glued label and compact international", value: "Tel+6903101", want: []PIIKind{PIIPhone}},
		{name: "phone with glued label and following date", value: "tel22123456 2026-12-08", want: []PIIKind{PIIPhone}},
		{name: "phone before glued date", value: "5551234567-2026-12-08", want: []PIIKind{PIIPhone}},
		{name: "phone with glued currency", value: "5551234567MXN", want: []PIIKind{PIIPhone}},
		{name: "phone with unicode digits and glued currency", value: "٢٢١٢٣٤٥٦MXN", want: []PIIKind{PIIPhone}},
		{name: "phone with glued non-currency suffix", value: "5551234567ABC", want: []PIIKind{PIIPhone}},
		{name: "labeled phone with glued non-currency suffix", value: "contacto_22123456ABC", want: []PIIKind{PIIPhone}},
		{name: "labeled phone with words before glued non-currency suffix", value: "contacto_interno_22123456ABC", want: []PIIKind{PIIPhone}},
		{name: "phone after prefixed plus with glued non-currency suffix", value: "aviso-+525551234567ABC", want: []PIIKind{PIIPhone}},
		{name: "short phone with glued plus and non-currency suffix", value: "aviso+6903101ABC", want: []PIIKind{PIIPhone}},
		{name: "short phone before short at sign", value: "aviso+6903101@15h", want: []PIIKind{PIIPhone}},
		{name: "short phone before invalid dotted domain", value: "aviso+6903101@15h..com", want: []PIIKind{PIIPhone}},
		{name: "short phone before invalid dotted suffix", value: "aviso+6903101@example.com..net", want: []PIIKind{PIIPhone}},
		{name: "short phone before dotted at sign", value: "aviso+6903101@example.com..@15h", want: []PIIKind{PIIPhone}},
		{name: "reference with non-currency suffix", value: "pedido-1234567890SKU"},
		{name: "reference with digits and non-currency suffix", value: "pedido42-1234567890SKU"},
		{name: "reference with plus outside the phone run", value: "C++-pedido-1234567890SKU"},
		{name: "phone after reference prefix and glued date", value: "pedido_5551234567-2026-12-08", want: []PIIKind{PIIPhone}},
		{name: "phone after reference prefix and dated suffix", value: "pedido_5551234567-2026-12-08_rev", want: []PIIKind{PIIPhone}},
		{name: "phone after numeric reference prefix", value: "pedido123456-5551234567-2026-12-08_rev", want: []PIIKind{PIIPhone}},
		{name: "label inside alphanumeric reference", value: "ORD1TEL22123456"},
		{name: "label inside letters reference", value: "ORDATEL22123456"},
		{name: "phone with underscore label and glued word", value: "nota_tel.22123456nota", want: []PIIKind{PIIPhone}},
		{name: "phone with hyphen label and glued word", value: "nota-tel.22123456nota", want: []PIIKind{PIIPhone}},
		{name: "phone with parenthesized label and glued word", value: "(tel.22123456nota)", want: []PIIKind{PIIPhone}},
		{name: "phone with label and parenthesized prefix", value: "tel.(555)123-4567nota", want: []PIIKind{PIIPhone}},
		{name: "phone with label and unicode digits", value: "tel.٢٢١٢٣٤٥٦nota", want: []PIIKind{PIIPhone}},
		{name: "phone with unicode digits after label", value: "contacto_interno_٢٢١٢٣٤٥٦", want: []PIIKind{PIIPhone}},
		{name: "phone with unicode digits in a note", value: "Llamar al ٢٢١٢٣٤٥٦ hoy", want: []PIIKind{PIIPhone}},
		{name: "phone with unicode x extension", value: "Llamar al ٢٢١٢٣٤٥٦x١٢٣ hoy", want: []PIIKind{PIIPhone}},
		{name: "phone with unicode ext extension", value: "٢٢١٢٣٤٥٦ext١٢٣", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension and multiple trailing dots", value: "22123456x123...", want: []PIIKind{PIIPhone}},
		{name: "phone with x extension, dots and currency", value: "22123456x123...MXN", want: []PIIKind{PIIPhone}},
		{name: "phone before labeled extension", value: "contacto_22123456:ext123", want: []PIIKind{PIIPhone}},
		{name: "phone with currency suffix and trailing dot", value: "555.123.4567.MXN.", want: []PIIKind{PIIPhone}},
		{name: "dni", value: "12345678Z", want: []PIIKind{PIINationalID}},
		{name: "dni with hyphen", value: "12345678-Z", want: []PIIKind{PIIPhone, PIINationalID}},
		{name: "dni in a note", value: "Documento (12345678 Z)", want: []PIIKind{PIIPhone, PIINationalID}},
		{name: "dni after underscore", value: "documento_12345678Z", want: []PIIKind{PIINationalID}},
		{name: "nie", value: "X1234567L", want: []PIIKind{PIINationalID}},
		{name: "iban", value: "ES91 2100 0418 4502 0005 1332", want: []PIIKind{PIIBankAccount}},
		{name: "iban followed by currency", value: "ES91 2100 0418 4502 0005 1332 EUR", want: []PIIKind{PIIBankAccount}},
		{name: "iban in parentheses", value: "Pago (ES91 2100 0418 4502 0005 1332) EUR", want: []PIIKind{PIIBankAccount}},
		{name: "iban after colon", value: "pago:ES9121000418450200051332", want: []PIIKind{PIIBankAccount}},
		{name: "iban after dot", value: "pago.ES9121000418450200051332", want: []PIIKind{PIIBankAccount}},
		{name: "iban and phone", value: "ES91 2100 0418 4502 0005 1332, llamar +52 55 1234 5678", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "iban and phone with words", value: "ES9121000418450200051332 y llamar al +52 55 1234 5678", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "iban and adjacent phone", value: "ES9121000418450200051332 5551234567", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "valid iban and adjacent phone with checksum collision", value: "ES9121000418450200051332 5551234550", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "phone before labeled iban", value: "5551234567:ES9121000418450200051332", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "phone before labeled iban with prefix", value: "Tel:+690 3101:ES9121000418450200051332", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "phone before dotted iban with prefix", value: "Tel:+690 3101.ES9121000418450200051332", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "phone before dotted iban", value: "5551234567.ES9121000418450200051332", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and dotted phone", value: "ES91 2100 0418 4502 0005 1332.5551234567", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and twelve digit dotted phone", value: "ES91 2100 0418 4502 0005 1332.525512345678", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and twelve digit dotted phone with trailing dot", value: "ES91 2100 0418 4502 0005 1332.525512345678.", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and formatted twelve digit phone", value: "ES91 2100 0418 4502 0005 1332.525.512.345678", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "iban and unrelated dotted identifier", value: "ES91 2100 0418 4502 0005 1332 referencia 1234.5678.90123456", want: []PIIKind{PIIBankAccount}},
		{name: "iban and short word before dotted identifier", value: "ES91 2100 0418 4502 0005 1332 nota 1234.5678.90123456", want: []PIIKind{PIIBankAccount}},
		{name: "iban and separate dotted identifier", value: "ES91 2100 0418 4502 0005 1332 1234.5678.90123456", want: []PIIKind{PIIBankAccount}},
		{name: "grouped iban and colon phone", value: "ES91 2100 0418 4502 0005 1332:5551234567", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and labeled grouped phone", value: "ES91 2100 0418 4502 0005 1332:+690 3101", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and dotted grouped phone", value: "ES91 2100 0418 4502 0005 1332.+690 3101", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "grouped iban and equals grouped phone", value: "ES91 2100 0418 4502 0005 1332=+690 3101", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "spaced iban after label", value: "pago:ES91 2100 0418 4502 0005 1332", want: []PIIKind{PIIBankAccount}},
		{name: "lowercase spaced iban", value: "es91 2100 0418 4502 0005 1332", want: []PIIKind{PIIBankAccount}},
		{name: "invalid iban next to phone", value: "ES00 2100 0418 4502 0005 1332 5551234567", want: []PIIKind{PIIPhone}},
		{name: "invalid iban and spaced phone", value: "ES00 2100 0418 4502 0005 1332 555 123 4567", want: []PIIKind{PIIPhone}},
		{name: "valid and invalid iban", value: "ES91 2100 0418 4502 0005 1332 y ES00 2100 0418 4502 0005 1332", want: []PIIKind{PIIBankAccount}},
		{name: "uuid with numeric tail", value: "550e8400-e29b-41d4-a8ab-123456789012"},
		{name: "uuid with numeric tail in text", value: "Referencia 550e8400-e29b-41d4-a8ab-123456789012"},
		{name: "uuid glued to numbers", value: "123456789550e8400-e29b-41d4-a716-446655440000987654321"},
		{name: "date is not a phone", value: "2026-12-07"},
		{name: "amount is not a phone", value: "1234567.89"},
		{name: "large amount without label", value: "12345678.90"},
		{name: "opaque reference", value: "cus_01H8XYZABCDEF"},
		{name: "invalid dni letter", value: "12345678A"},
		{name: "invalid iban checksum", value: "ES00 2100 0418 4502 0005 1332"},
		{name: "grouped iban with twelve digit group", value: "ES91 210004184502 00051332", want: []PIIKind{PIIBankAccount}},
		{name: "dotted grouped iban", value: "ES91 210004184502.00051332", want: []PIIKind{PIIBankAccount}},
		{name: "dashed iban", value: "ES91-2100-0418-4502-0005-1332", want: []PIIKind{PIIBankAccount}},
		{name: "dashed iban after underscore", value: "pago_ES91-2100-0418-4502-0005-1332", want: []PIIKind{PIIBankAccount}},
		{name: "dashed iban with glued currency", value: "pago_ES91-2100-0418-4502-0005-1332EUR", want: []PIIKind{PIIBankAccount}},
		{name: "maximum length iban with glued currency", value: "LC82-TEST-0000-0000-0000-0000-0000-0001EUR", want: []PIIKind{PIIBankAccount}},
		{name: "iban ending in letters with glued currency", value: "MU65-TEST-0102-1111-1111-1111-001M-UREUR", want: []PIIKind{PIIBankAccount}},
		{name: "maximum length letter-ending iban with currency", value: "LC56-TEST-0000-0000-0000-0000-0000-00ABEUR", want: []PIIKind{PIIBankAccount}},
		{name: "dashed iban and phone", value: "ES91-2100-0418-4502-0005-1332-5551234567", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "dashed iban and segmented phone", value: "ES91-2100-0418-4502-0005-1332-555-123-4567", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "dashed iban and spaced international phone", value: "ES91-2100-0418-4502-0005-1332-+690 3101", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "dashed iban and phone before glued date", value: "ES91-2100-0418-4502-0005-1332-5551234567-2026-12-08", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "spaced international phone before dashed iban", value: "+690 3101-ES91-2100-0418-4502-0005-1332", want: []PIIKind{PIIBankAccount, PIIPhone}},
		{name: "short groups on both sides of iban", value: "3101-ES91-2100-0418-4502-0005-1332-555", want: []PIIKind{PIIBankAccount}},
		{name: "short groups on both sides of split iban", value: "3101-ES91-2100-0418 4502-0005-1332-555", want: []PIIKind{PIIBankAccount}},
		{name: "dashed iban and glued date", value: "ES91-2100-0418-4502-0005-1332-2026-12-08", want: []PIIKind{PIIBankAccount}},
		{name: "invalid iban with word and phone", value: "ES00 referencia 5551234567", want: []PIIKind{PIIPhone}},
		{name: "invalid iban with short words and phone", value: "ES00 dato ref 5551234567890", want: []PIIKind{PIIPhone}},
		{name: "invalid british iban with letter bank code", value: "GB00 WEST 1234 5698 7654 32"},
		{name: "dotted grouped iban with currency", value: "ES91 210004184502.00051332-MXN", want: []PIIKind{PIIBankAccount}},
		{name: "punctuation only", value: strings.Repeat("! ", 100)},
		{name: "sixteen digit run", value: "1234567890123456"},
		{name: "formatted sixteen digit run", value: "pedido_1234-5678-9012-3456"},
		{name: "dotted sixteen digit identifier", value: "1234.5678.90123456"},
		{name: "prefixed dotted sixteen digit identifier", value: "pedido-1234.5678.90123456"},
		{name: "long separator run", value: strings.Repeat("1-", 2000)},
		{name: "long dotted numeric run", value: strings.Repeat("1.", 2000)},
		{name: "long alphabetic suffix run", value: "A" + strings.Repeat("-AA", 2000)},
		{name: "long alpha separator run", value: strings.Repeat("A-", 10000) + "A"},
		{name: "long date run", value: strings.Repeat("2026-12-08-", 1000)},
		{name: "long valid iban run", value: strings.Repeat("ES9121000418450200051332 ", 2000), want: []PIIKind{PIIBankAccount}},
		{name: "unicode phone with long separator run", value: "contacto_interno_٢٢١٢" + strings.Repeat("-", 50) + "٣٤٥٦", want: []PIIKind{PIIPhone}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := valuePIIKinds(tt.value)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("valuePIIKinds(%q) = %v, want %v", tt.value, got, tt.want)
			}
		})
	}
}

func TestDetectPIIFieldNameOnly(t *testing.T) {
	metadata := map[string]string{
		"ana@example.com": "",
		"5551234567":      "",
	}
	want := []PIIFinding{
		{Kind: PIIEmail},
		{Kind: PIIPhone},
	}
	if got := DetectPII(metadata); !slices.Equal(got, want) {
		t.Fatalf("DetectPII() = %v, want redacted fields %v", got, want)
	}
	findings := DetectPII(metadata)
	for _, finding := range findings {
		if finding.Field != "" {
			t.Fatalf("PII field name leaked in finding: %v", finding)
		}
	}
}

func TestDetectPIIDistinctPIIKeys(t *testing.T) {
	metadata := map[string]string{
		"ana@example.com": "nota",
		"bea@example.com": "nota",
	}
	want := []PIIFinding{
		{Kind: PIIEmail},
		{Kind: PIIEmail},
	}
	if got := DetectPII(metadata); !slices.Equal(got, want) {
		t.Fatalf("DetectPII() = %v, want two redacted email findings %v", got, want)
	}
}

func TestWarnPIIReportsWithoutBlockingOrLeaking(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	metadata := map[string]string{
		"email":               "ana@example.com",
		"contact_phone":       "+52 55 1234 5678",
		"ana@example.com":     "ana@example.com", // The field name is PII too.
		"12345678-Z":          "ana@example.com", // A DNI used as a key is PII.
		"12345678-Z.":         "ana@example.com", // Trailing punctuation must not defeat redaction.
		"documento_12345678Z": "ana@example.com", // Underscore-embedded DNI is PII too.
		"customer_ref":        "cus_01H8XYZABCDEF",
	}
	before := maps.Clone(metadata)

	findings := WarnPII(logger, metadata)
	if len(findings) != 11 {
		t.Fatalf("WarnPII() = %v, want eleven findings with redacted PII fields", findings)
	}
	// Warning mode must not block or alter the caller's operation.
	if !maps.Equal(metadata, before) {
		t.Fatal("WarnPII mutated the metadata")
	}
	if _, ok := metadata["customer_ref"]; !ok {
		t.Fatal("WarnPII removed a clean field")
	}

	raw := logs.String()
	for _, secret := range []string{
		"ana@example.com",
		"+52 55 1234 5678",
		"12345678-Z",
		"documento_12345678Z",
	} {
		if strings.Contains(raw, secret) {
			t.Fatalf("log contains the personal value %q: %s", secret, raw)
		}
	}

	lines := strings.Split(strings.TrimSpace(raw), "\n")
	if len(lines) != len(findings) {
		t.Fatalf("logged %d lines, want %d: %s", len(lines), len(findings), raw)
	}
	redacted := false
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		if entry["msg"] != "pii_suspected" || entry["level"] != "WARN" {
			t.Fatalf("unexpected log entry: %v", entry)
		}
		if entry["kind"] == "" {
			t.Fatalf("log entry lacks kind: %v", entry)
		}
		if _, ok := entry["field_redacted"]; ok {
			redacted = true
			if _, ok := entry["field"]; ok {
				t.Fatalf("redacted entry still logs a field: %v", entry)
			}
		}
	}
	if !redacted {
		t.Fatal("a PII field name was logged without redaction")
	}
}

func TestDetectPIIAccentedFieldNames(t *testing.T) {
	metadata := map[string]string{
		"teléfono":           "sin verificar",
		"correo_electrónico": "sin verificar",
		"móvil":              "sin verificar",
	}
	want := []PIIFinding{
		{Field: "correo_electrónico", Kind: PIIEmail},
		{Field: "móvil", Kind: PIIPhone},
		{Field: "teléfono", Kind: PIIPhone},
	}
	if got := DetectPII(metadata); !slices.Equal(got, want) {
		t.Fatalf("DetectPII() = %v, want %v", got, want)
	}
}

func TestWarnPIIRedactsPIIFieldNames(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	metadata := map[string]string{
		"ES9121000418450200051332.":                  "ana@example.com",
		"pago_ES91-2100-0418-4502-0005-1332":         "ana@example.com",
		"pago_ES91-2100-0418-4502-0005-1332EUR":      "ana@example.com",
		"LC82-TEST-0000-0000-0000-0000-0000-0001EUR": "ana@example.com",
		"MU65-TEST-0102-1111-1111-1111-001M-UREUR":   "ana@example.com",
		"LC56-TEST-0000-0000-0000-0000-0000-00ABEUR": "ana@example.com",
	}
	findings := WarnPII(logger, metadata)
	if len(findings) != 12 {
		t.Fatalf("WarnPII() = %v, want IBAN and email findings", findings)
	}
	raw := logs.String()
	for _, secret := range []string{"ES9121000418450200051332", "pago_ES91-2100-0418-4502-0005-1332", "pago_ES91-2100-0418-4502-0005-1332EUR", "LC82-TEST-0000-0000-0000-0000-0000-0001EUR", "MU65-TEST-0102-1111-1111-1111-001M-UREUR", "LC56-TEST-0000-0000-0000-0000-0000-00ABEUR", "ana@example.com"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("log contains %q: %s", secret, raw)
		}
	}
	if !strings.Contains(raw, `"field_redacted":true`) {
		t.Fatalf("PII field name was not redacted: %s", raw)
	}
}

func TestWarnPIIRedactsPhoneFieldNames(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	metadata := map[string]string{
		"555.123.4567.MXN":                       "ana@example.com",
		"contacto_22123456":                      "ana@example.com",
		"22123456x123":                           "ana@example.com",
		"22123456x123.":                          "ana@example.com",
		"22123456x123...":                        "ana@example.com",
		"22123456x123...MXN":                     "ana@example.com",
		"22123456x123.-":                         "ana@example.com",
		"22123456x123-MXN":                       "ana@example.com",
		"22123456x123,-":                         "ana@example.com",
		"22123456x123.ext123":                    "ana@example.com",
		"22123456x123ext123":                     "ana@example.com",
		"22123456x123.éxt123":                    "ana@example.com",
		"tel.22123456.12":                        "ana@example.com",
		"22123456ext123":                         "ana@example.com",
		"tel.22123456ext123nota":                 "ana@example.com",
		"tel.22123456nota":                       "ana@example.com",
		"nota_tel.22123456nota":                  "ana@example.com",
		"nota-tel.22123456nota":                  "ana@example.com",
		"tel22123456":                            "ana@example.com",
		"5551234567-2026-12-08":                  "ana@example.com",
		"5551234567MXN":                          "ana@example.com",
		"pedido_5551234567-2026-12-08":           "ana@example.com",
		"pedido_5551234567-2026-12-08_rev":       "ana@example.com",
		"pedido123456-5551234567-2026-12-08_rev": "ana@example.com",
		"contacto_22123456:ext123":               "ana@example.com",
	}
	findings := WarnPII(logger, metadata)
	if len(findings) != 50 {
		t.Fatalf("WarnPII() = %v, want phone and email findings for every key", findings)
	}
	raw := logs.String()
	for _, secret := range []string{"555.123.4567.MXN", "contacto_22123456", "22123456x123", "22123456x123.", "22123456x123...", "22123456x123...MXN", "22123456x123.-", "22123456x123-MXN", "22123456x123,-", "22123456x123.ext123", "22123456x123ext123", "22123456x123.éxt123", "tel.22123456.12", "22123456ext123", "tel.22123456ext123nota", "tel.22123456nota", "nota_tel.22123456nota", "nota-tel.22123456nota", "tel22123456", "5551234567-2026-12-08", "5551234567MXN", "pedido_5551234567-2026-12-08", "pedido_5551234567-2026-12-08_rev", "pedido123456-5551234567-2026-12-08_rev", "contacto_22123456:ext123", "ana@example.com"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("log contains %q: %s", secret, raw)
		}
	}
	if !strings.Contains(raw, `"field_redacted":true`) {
		t.Fatalf("PII field name was not redacted: %s", raw)
	}
}

func TestWarnPIICleanMetadataIsSilent(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	findings := WarnPII(logger, map[string]string{
		"customer_ref": "cus_01H8XYZABCDEF",
		"currency":     "MXN",
		"amount":       "12.50",
		"date":         "2026-12-07",
	})
	if len(findings) != 0 || logs.Len() != 0 {
		t.Fatalf("clean metadata produced findings %v and logs %q", findings, logs.String())
	}
}
