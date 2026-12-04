package money

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type moneyJSON struct {
	Amount   string `json:"amount"`
	Currency string `json:"currency"`
}

// MarshalJSON encodes Money as {"amount":"60.00","currency":"MXN"}. The amount
// is always a string with the currency's exact number of decimals.
func (m Money) MarshalJSON() ([]byte, error) {
	exponent, ok := Exponent(m.Currency)
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrUnknownCurrency, m.Currency)
	}
	return json.Marshal(moneyJSON{Amount: formatMinor(m.Minor, exponent), Currency: m.Currency})
}

// UnmarshalJSON decodes an amount from a string. It rejects JSON numbers,
// unknown fields and duplicate keys so an ambiguous document cannot choose a
// value silently. Keys are checked before their values are tokenized, so a
// rejected array or unknown value is not copied into memory.
func (m *Money) UnmarshalJSON(data []byte) error {
	// Reject a non-object root before Token can materialize a large scalar.
	first := nextNonSpace(data, 0)
	if first >= len(data) || data[first] != '{' {
		return fmt.Errorf("%w: expected a JSON object", ErrInvalidAmount)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var wire moneyJSON
	seen := make(map[string]bool, 2)

	token, err := decoder.Token()
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	delim, ok := token.(json.Delim)
	if !ok || delim != '{' {
		return fmt.Errorf("%w: expected a JSON object", ErrInvalidAmount)
	}
	for decoder.More() {
		// Bound the raw key before Token decodes a huge rejected key.
		keyStart, ok := nextKeyStart(data, decoder.InputOffset())
		if !ok {
			return fmt.Errorf("%w: expected a JSON object key", ErrInvalidAmount)
		}
		keyEnd, ok := quotedValueEnd(data, keyStart)
		if !ok || keyEnd-keyStart > maxJSONValueLength {
			return fmt.Errorf("%w: object key is too long", ErrInvalidAmount)
		}
		keyToken, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
		}
		key, ok := keyToken.(string)
		if !ok {
			return fmt.Errorf("%w: expected a JSON object key", ErrInvalidAmount)
		}
		switch key {
		case "amount", "currency":
		default:
			return fmt.Errorf("%w: unknown field %q", ErrInvalidAmount, key)
		}
		if seen[key] {
			return fmt.Errorf("%w: duplicate field %q", ErrInvalidAmount, key)
		}
		seen[key] = true

		// Check the first byte of the value before Token decodes it: numbers,
		// booleans, null, arrays and objects are rejected without being copied.
		// Strings are bounded by their raw quoted length first.
		start, ok := nextValueStart(data, decoder.InputOffset())
		if !ok || data[start] != '"' {
			return fmt.Errorf("%w: field %q must be a string", ErrInvalidAmount, key)
		}
		end, ok := quotedValueEnd(data, start)
		if !ok || end-start > maxJSONValueLength {
			return fmt.Errorf("%w: field %q is too long", ErrInvalidAmount, key)
		}
		valueToken, err := decoder.Token()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
		}
		value, ok := valueToken.(string)
		if !ok {
			return fmt.Errorf("%w: field %q must be a string", ErrInvalidAmount, key)
		}
		switch key {
		case "amount":
			wire.Amount = value
		case "currency":
			wire.Currency = value
		}
	}
	if _, err := decoder.Token(); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	// Check the bytes after the closing brace directly: Token would decode a
	// trailing scalar before it could be rejected.
	offset := decoder.InputOffset()
	if offset < 0 || offset > int64(len(data)) {
		return fmt.Errorf("%w: invalid decoder offset", ErrInvalidAmount)
	}
	if nextNonSpace(data, int(offset)) != len(data) {
		return fmt.Errorf("%w: trailing JSON data", ErrInvalidAmount)
	}
	if !seen["amount"] || !seen["currency"] {
		return fmt.Errorf("%w: amount and currency are required", ErrInvalidAmount)
	}

	parsed, err := Parse(wire.Amount, wire.Currency)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// maxJSONValueLength bounds one raw quoted field. A valid amount is at most
// 128 bytes and remains below this limit even with every digit escaped, so the
// bound only rejects strings that Parse would discard anyway.
const maxJSONValueLength = 1024

// nextValueStart returns the index of the first byte of the value that follows
// the most recently read key. InputOffset points at the end of the key token;
// this skips the colon and any JSON whitespace without consuming the decoder.
// nextKeyStart returns the index of the opening quote of the next object key.
// InputOffset points after the previous token; this skips whitespace and the
// comma that may separate the previous value from the key.
func nextKeyStart(data []byte, offset int64) (int, bool) {
	if offset < 0 || offset >= int64(len(data)) {
		return 0, false
	}
	i := nextNonSpace(data, int(offset))
	if i < len(data) && data[i] == ',' {
		i = nextNonSpace(data, i+1)
	}
	if i >= len(data) || data[i] != '"' {
		return 0, false
	}
	return i, true
}

func nextValueStart(data []byte, offset int64) (int, bool) {
	if offset < 0 || offset >= int64(len(data)) {
		return 0, false
	}
	i := nextNonSpace(data, int(offset))
	if i >= len(data) || data[i] != ':' {
		return 0, false
	}
	i = nextNonSpace(data, i+1)
	if i >= len(data) {
		return 0, false
	}
	return i, true
}

func nextNonSpace(data []byte, start int) int {
	for start < len(data) && isJSONSpace(data[start]) {
		start++
	}
	return start
}

// quotedValueEnd returns the index just past the closing quote of the JSON
// string that starts at start. The scan stops after maxJSONValueLength bytes,
// so an oversized rejected string is not traversed in full.
func quotedValueEnd(data []byte, start int) (int, bool) {
	limit := start + maxJSONValueLength + 1
	if limit > len(data) {
		limit = len(data)
	}
	for i := start + 1; i < limit; i++ {
		switch data[i] {
		case '\\':
			i++ // Skip the escaped byte; \uXXXX continues as ordinary bytes.
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
