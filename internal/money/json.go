package money

import (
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

// maxJSONValueLength bounds one raw quoted key or value. A valid amount is at
// most 128 bytes and remains below this limit even with every digit escaped,
// so the bound only rejects strings that Parse would discard anyway.
const maxJSONValueLength = 1024

// UnmarshalJSON decodes an amount from a string. It walks the object directly
// over data instead of using json.Decoder: whitespace is skipped in place,
// unknown fields are rejected before their values are read, and no rejected or
// oversized value is copied. It requires exactly amount and currency as
// non-null strings and rejects duplicate keys.
func (m *Money) UnmarshalJSON(data []byte) error {
	i := nextNonSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return fmt.Errorf("%w: expected a JSON object", ErrInvalidAmount)
	}
	i++

	var wire moneyJSON
	seen := make(map[string]bool, 2)
	first := true
	for {
		i = nextNonSpace(data, i)
		if i >= len(data) {
			return fmt.Errorf("%w: unterminated JSON object", ErrInvalidAmount)
		}
		if data[i] == '}' {
			i++
			break
		}
		if !first {
			if data[i] != ',' {
				return fmt.Errorf("%w: expected ',' or '}'", ErrInvalidAmount)
			}
			i = nextNonSpace(data, i+1)
			if i >= len(data) {
				return fmt.Errorf("%w: unterminated JSON object", ErrInvalidAmount)
			}
			if data[i] == '}' {
				return fmt.Errorf("%w: trailing comma", ErrInvalidAmount)
			}
		}
		if data[i] != '"' {
			return fmt.Errorf("%w: expected a JSON object key", ErrInvalidAmount)
		}
		keyEnd, ok := quotedValueEnd(data, i)
		if !ok || keyEnd-i > maxJSONValueLength {
			return fmt.Errorf("%w: invalid or oversized object key", ErrInvalidAmount)
		}
		key, err := decodeJSONString(data[i:keyEnd])
		if err != nil {
			return err
		}
		i = keyEnd
		switch key {
		case "amount", "currency":
		default:
			return fmt.Errorf("%w: unknown field %q", ErrInvalidAmount, key)
		}
		if seen[key] {
			return fmt.Errorf("%w: duplicate field %q", ErrInvalidAmount, key)
		}
		seen[key] = true

		i = nextNonSpace(data, i)
		if i >= len(data) || data[i] != ':' {
			return fmt.Errorf("%w: expected ':' after field %q", ErrInvalidAmount, key)
		}
		i = nextNonSpace(data, i+1)
		if i >= len(data) || data[i] != '"' {
			return fmt.Errorf("%w: field %q must be a string", ErrInvalidAmount, key)
		}
		valueEnd, ok := quotedValueEnd(data, i)
		if !ok || valueEnd-i > maxJSONValueLength {
			return fmt.Errorf("%w: field %q is too long", ErrInvalidAmount, key)
		}
		value, err := decodeJSONString(data[i:valueEnd])
		if err != nil {
			return err
		}
		i = valueEnd
		switch key {
		case "amount":
			wire.Amount = value
		case "currency":
			wire.Currency = value
		}
		first = false
	}

	if nextNonSpace(data, i) != len(data) {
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

func decodeJSONString(raw []byte) (string, error) {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	return value, nil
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

func nextNonSpace(data []byte, start int) int {
	for start < len(data) && isJSONSpace(data[start]) {
		start++
	}
	return start
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
