// Package money implements exact monetary amounts in ISO 4217 minor units.
// Amounts are int64 minor units and rates are exact decimals parsed with
// math/big.Rat; the package never uses binary floating point.
package money

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
)

var (
	// ErrInvalidAmount reports a malformed decimal amount.
	ErrInvalidAmount = errors.New("invalid money amount")
	// ErrUnknownCurrency reports a code outside the supported ISO 4217 table.
	ErrUnknownCurrency = errors.New("unknown ISO 4217 currency")
	// ErrCurrencyMismatch reports an operation between different currencies.
	ErrCurrencyMismatch = errors.New("currency mismatch")
	// ErrOverflow reports a result outside the int64 minor-unit range.
	ErrOverflow = errors.New("money overflow")
	// ErrInvalidRate reports a malformed rate.
	ErrInvalidRate = errors.New("invalid rate")
	// ErrUnsupportedRounding reports a rounding mode the package does not implement.
	ErrUnsupportedRounding = errors.New("unsupported rounding mode")
)

// Money is an exact amount in minor units of one ISO 4217 currency.
// Build values with New, Parse or UnmarshalJSON so the currency is checked.
type Money struct {
	Minor    int64  // minor units: MXN 60.00 -> 6000
	Currency string // ISO 4217 code
}

// RoundingMode selects how MulRate rounds fractional minor units.
type RoundingMode int

const (
	// HalfUp rounds ties away from zero: 2.5 -> 3 and -2.5 -> -3.
	HalfUp RoundingMode = iota
)

// New returns an amount in minor units of a supported currency.
func New(minor int64, currency string) (Money, error) {
	if !IsCurrency(currency) {
		return Money{}, fmt.Errorf("%w: %q", ErrUnknownCurrency, currency)
	}
	return Money{Minor: minor, Currency: currency}, nil
}

// Validate reports whether the currency belongs to the supported ISO 4217
// table. It is useful for values built as struct literals, for example from a
// database row.
func (m Money) Validate() error {
	if !IsCurrency(m.Currency) {
		return fmt.Errorf("%w: %q", ErrUnknownCurrency, m.Currency)
	}
	return nil
}

// Add returns m + other. Unsupported currencies, mixed currencies and int64
// overflow are errors.
func (m Money) Add(other Money) (Money, error) {
	if err := m.Validate(); err != nil {
		return Money{}, err
	}
	if err := other.Validate(); err != nil {
		return Money{}, err
	}
	if m.Currency != other.Currency {
		return Money{}, fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, m.Currency, other.Currency)
	}
	sum := m.Minor + other.Minor
	if (other.Minor > 0 && sum < m.Minor) || (other.Minor < 0 && sum > m.Minor) {
		return Money{}, fmt.Errorf("%w: %s", ErrOverflow, m.Currency)
	}
	return Money{Minor: sum, Currency: m.Currency}, nil
}

// Sub returns m - other. Unsupported currencies, mixed currencies and int64
// overflow are errors.
func (m Money) Sub(other Money) (Money, error) {
	if err := m.Validate(); err != nil {
		return Money{}, err
	}
	if err := other.Validate(); err != nil {
		return Money{}, err
	}
	if m.Currency != other.Currency {
		return Money{}, fmt.Errorf("%w: %s and %s", ErrCurrencyMismatch, m.Currency, other.Currency)
	}
	difference := m.Minor - other.Minor
	if (other.Minor > 0 && difference > m.Minor) || (other.Minor < 0 && difference < m.Minor) {
		return Money{}, fmt.Errorf("%w: %s", ErrOverflow, m.Currency)
	}
	return Money{Minor: difference, Currency: m.Currency}, nil
}

// MulRate multiplies m by rate, an exact decimal such as "0.07", and rounds the
// result to the nearest minor unit. Rates may carry more than nine decimal
// places. Decimal exponents and fractions are rejected to keep parsing bounded.
func (m Money) MulRate(rate string, mode RoundingMode) (Money, error) {
	if err := m.Validate(); err != nil {
		return Money{}, err
	}
	if mode != HalfUp {
		return Money{}, fmt.Errorf("%w: %d", ErrUnsupportedRounding, mode)
	}
	value, err := parseRate(rate)
	if err != nil {
		return Money{}, err
	}
	product := new(big.Rat).Mul(new(big.Rat).SetInt64(m.Minor), value)
	rounded := roundHalfUp(product)
	if !rounded.IsInt64() {
		return Money{}, fmt.Errorf("%w: %s at rate %s", ErrOverflow, m.Currency, rate)
	}
	return Money{Minor: rounded.Int64(), Currency: m.Currency}, nil
}

const maxRateLength = 64

// parseRate accepts a plain decimal with an optional sign, at least one digit
// before the point and at least one digit after it.
func parseRate(rate string) (*big.Rat, error) {
	if rate == "" || len(rate) > maxRateLength {
		return nil, fmt.Errorf("%w: malformed decimal", ErrInvalidRate)
	}
	digits, point := 0, false
	for i := 0; i < len(rate); i++ {
		c := rate[i]
		if i == 0 && (c == '+' || c == '-') {
			continue
		}
		switch {
		case c == '.':
			if point || digits == 0 {
				return nil, fmt.Errorf("%w: malformed decimal", ErrInvalidRate)
			}
			point = true
		case c >= '0' && c <= '9':
			digits++
		default:
			return nil, fmt.Errorf("%w: malformed decimal", ErrInvalidRate)
		}
	}
	if digits == 0 || rate[len(rate)-1] == '.' {
		return nil, fmt.Errorf("%w: malformed decimal", ErrInvalidRate)
	}
	value, ok := new(big.Rat).SetString(rate)
	if !ok {
		return nil, fmt.Errorf("%w: malformed decimal", ErrInvalidRate)
	}
	return value, nil
}

// roundHalfUp rounds value to an integer, with ties away from zero.
func roundHalfUp(value *big.Rat) *big.Int {
	quotient := new(big.Int)
	remainder := new(big.Int)
	quotient.QuoRem(value.Num(), value.Denom(), remainder)
	// big.Rat keeps the denominator positive, so the sign lives in the
	// numerator. HALF_UP rounds a tie away from zero.
	twice := new(big.Int).Lsh(new(big.Int).Abs(remainder), 1)
	if twice.Cmp(value.Denom()) >= 0 {
		if value.Num().Sign() < 0 {
			quotient.Sub(quotient, big.NewInt(1))
		} else {
			quotient.Add(quotient, big.NewInt(1))
		}
	}
	return quotient
}

const maxAmountLength = 128

// Parse converts a decimal amount such as "60.00" into the currency's minor
// units. It accepts fewer decimals than the currency exponent and pads zeros,
// but rejects extra decimals instead of rounding implicitly.
func Parse(amount, currency string) (Money, error) {
	exponent, ok := Exponent(currency)
	if !ok {
		return Money{}, fmt.Errorf("%w: %q", ErrUnknownCurrency, currency)
	}
	minor, err := parseAmount(amount, exponent)
	if err != nil {
		return Money{}, err
	}
	return Money{Minor: minor, Currency: currency}, nil
}

func parseAmount(amount string, exponent int) (int64, error) {
	return parseAmountBytes([]byte(amount), exponent)
}

// parseAmountBytes is the allocation-free form used by the JSON decoder.
func parseAmountBytes(amount []byte, exponent int) (int64, error) {
	if len(amount) == 0 || len(amount) > maxAmountLength {
		return 0, fmt.Errorf("%w: malformed decimal", ErrInvalidAmount)
	}
	negative := false
	switch amount[0] {
	case '-':
		negative = true
		amount = amount[1:]
	case '+':
		amount = amount[1:]
	}
	if len(amount) == 0 {
		return 0, fmt.Errorf("%w: malformed decimal", ErrInvalidAmount)
	}

	digitsBefore, digitsAfter := 0, 0
	point := false
	for _, c := range amount {
		switch {
		case c == '.':
			if point || digitsBefore == 0 {
				return 0, fmt.Errorf("%w: malformed decimal", ErrInvalidAmount)
			}
			point = true
		case c >= '0' && c <= '9':
			if point {
				digitsAfter++
			} else {
				digitsBefore++
			}
		default:
			return 0, fmt.Errorf("%w: malformed decimal", ErrInvalidAmount)
		}
	}
	if digitsBefore == 0 || (point && digitsAfter == 0) {
		return 0, fmt.Errorf("%w: malformed decimal", ErrInvalidAmount)
	}
	if digitsAfter > exponent {
		return 0, fmt.Errorf("%w: too many decimal places", ErrInvalidAmount)
	}

	var magnitude uint64
	for _, c := range amount {
		if c == '.' {
			continue
		}
		digit := uint64(c - '0')
		if magnitude > (math.MaxUint64-digit)/10 {
			return 0, fmt.Errorf("%w: decimal outside int64", ErrOverflow)
		}
		magnitude = magnitude*10 + digit
	}
	for i := digitsAfter; i < exponent; i++ {
		if magnitude > math.MaxUint64/10 {
			return 0, fmt.Errorf("%w: decimal outside int64", ErrOverflow)
		}
		magnitude *= 10
	}

	if negative {
		if magnitude > uint64(math.MaxInt64)+1 {
			return 0, fmt.Errorf("%w: decimal outside int64", ErrOverflow)
		}
		if magnitude == uint64(math.MaxInt64)+1 {
			return math.MinInt64, nil
		}
		return -int64(magnitude), nil
	}
	if magnitude > uint64(math.MaxInt64) {
		return 0, fmt.Errorf("%w: decimal outside int64", ErrOverflow)
	}
	return int64(magnitude), nil
}

// String returns the decimal amount followed by the currency, for example
// "60.00 MXN". Use MarshalJSON for the wire representation.
func (m Money) String() string {
	exponent, ok := Exponent(m.Currency)
	if !ok {
		return fmt.Sprintf("%d %s", m.Minor, m.Currency)
	}
	return formatMinor(m.Minor, exponent) + " " + m.Currency
}

// formatMinor renders minor units with exactly exponent decimal places.
func formatMinor(minor int64, exponent int) string {
	if exponent == 0 {
		return strconv.FormatInt(minor, 10)
	}
	if minor < 0 {
		// Convert without overflowing on math.MinInt64.
		magnitude := uint64(-(minor + 1)) + 1
		return "-" + formatMagnitude(magnitude, exponent)
	}
	return formatMagnitude(uint64(minor), exponent)
}

func formatMagnitude(magnitude uint64, exponent int) string {
	digits := strconv.FormatUint(magnitude, 10)
	if len(digits) <= exponent {
		digits = strings.Repeat("0", exponent-len(digits)+1) + digits
	}
	return digits[:len(digits)-exponent] + "." + digits[len(digits)-exponent:]
}
