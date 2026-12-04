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

// UnmarshalJSON decodes an amount from a string. JSON numbers are rejected so a
// binary float never reaches a monetary value.
func (m *Money) UnmarshalJSON(data []byte) error {
	var wire struct {
		Amount   *string `json:"amount"`
		Currency *string `json:"currency"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAmount, err)
	}
	if wire.Amount == nil || wire.Currency == nil {
		return fmt.Errorf("%w: amount and currency are required", ErrInvalidAmount)
	}
	parsed, err := Parse(*wire.Amount, *wire.Currency)
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}
