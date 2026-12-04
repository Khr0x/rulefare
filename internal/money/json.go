package money

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

const maxJSONLength = 512

// UnmarshalJSON decodes an amount from a string. It rejects JSON numbers,
// unknown fields and duplicate keys so an ambiguous document cannot choose a
// value silently. A valid Money document is tiny, so the size is bounded
// before decoding. Keys are checked before their values are tokenized, so a
// rejected value is not copied into memory.
func (m *Money) UnmarshalJSON(data []byte) error {
	if len(data) > maxJSONLength {
		return fmt.Errorf("%w: JSON document too large", ErrInvalidAmount)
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

		// Token decodes a string without materializing arrays or objects.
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
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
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
