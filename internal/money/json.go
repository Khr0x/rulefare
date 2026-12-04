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

// UnmarshalJSON decodes an amount from a string. It rejects JSON numbers,
// unknown fields and duplicate keys so an ambiguous document cannot choose a
// value silently.
func (m *Money) UnmarshalJSON(data []byte) error {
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
		if seen[key] {
			return fmt.Errorf("%w: duplicate field %q", ErrInvalidAmount, key)
		}
		seen[key] = true

		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
		}
		if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%w: field %q must not be null", ErrInvalidAmount, key)
		}
		switch key {
		case "amount":
			if err := json.Unmarshal(raw, &wire.Amount); err != nil {
				return fmt.Errorf("%w: amount must be a string", ErrInvalidAmount)
			}
		case "currency":
			if err := json.Unmarshal(raw, &wire.Currency); err != nil {
				return fmt.Errorf("%w: currency must be a string", ErrInvalidAmount)
			}
		default:
			return fmt.Errorf("%w: unknown field %q", ErrInvalidAmount, key)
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
