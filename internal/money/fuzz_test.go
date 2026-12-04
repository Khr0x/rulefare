package money

import (
	"math"
	"math/big"
	"regexp"
	"strings"
	"testing"
)

// decimalPattern is the reference grammar for amounts and rates: an optional
// sign, at least one integer digit and, if present, at least one fractional
// digit.
var decimalPattern = regexp.MustCompile(`^[+-]?[0-9]+(?:\.[0-9]+)?$`)

// referenceParse decides independently whether Parse should accept amount and
// currency, and which minor units it must return. It uses math/big instead of
// the implementation's decimal string handling so a broken rejection cannot
// hide behind a shared helper.
func referenceParse(amount, currency string) (int64, bool) {
	exponent, ok := Exponent(currency)
	if !ok || amount == "" || len(amount) > maxAmountLength || !decimalPattern.MatchString(amount) {
		return 0, false
	}
	_, fraction, hasFraction := strings.Cut(amount, ".")
	if hasFraction && len(fraction) > exponent {
		return 0, false
	}
	normalized := strings.TrimPrefix(amount, "+")
	value, ok := new(big.Rat).SetString(normalized)
	if !ok {
		return 0, false
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(exponent)), nil)
	scaled := new(big.Rat).Mul(value, new(big.Rat).SetInt(scale))
	if !scaled.IsInt() {
		return 0, false
	}
	minor := scaled.Num()
	if !minor.IsInt64() {
		return 0, false
	}
	return minor.Int64(), true
}

// referenceMulRate independently computes the HALF_UP result for a valid rate.
// A valid rate whose exact result overflows int64 is not representable, so it
// is reported as invalid and MulRate must return an error.
func referenceMulRate(minor int64, rate string) (int64, bool) {
	if rate == "" || len(rate) > maxRateLength || !decimalPattern.MatchString(rate) {
		return 0, false
	}
	value, ok := new(big.Rat).SetString(strings.TrimPrefix(rate, "+"))
	if !ok {
		return 0, false
	}
	product := new(big.Rat).Mul(new(big.Rat).SetInt64(minor), value)
	rounded, ok := new(big.Int).SetString(product.FloatString(0), 10)
	if !ok || !rounded.IsInt64() {
		return 0, false
	}
	return rounded.Int64(), true
}

type parseInput struct {
	amount   string
	currency string
}

var parseSeeds = []parseInput{
	{amount: "60.00", currency: "MXN"},
	{amount: "8000.00", currency: "MXN"},
	{amount: "-0.01", currency: "USD"},
	{amount: "2.50", currency: "CAD"},
	{amount: "3.75", currency: "CHF"},
	{amount: "42.00", currency: "CHF"},
	{amount: "1000", currency: "JPY"},
	{amount: "7.123", currency: "KWD"},
	{amount: "0.6000", currency: "UYW"},
}

func FuzzMoneyParse(f *testing.F) {
	for _, seed := range parseSeeds {
		f.Add(seed.amount, seed.currency)
	}
	for _, seed := range []parseInput{
		{amount: "1.234", currency: "MXN"},
		{amount: "", currency: "MXN"},
		{amount: "1.00", currency: "ABC"},
	} {
		f.Add(seed.amount, seed.currency)
	}

	f.Fuzz(func(t *testing.T, amount, currency string) {
		want, valid := referenceParse(amount, currency)
		got, err := Parse(amount, currency)
		if valid {
			if err != nil || got.Minor != want || got.Currency != currency {
				t.Fatalf("Parse(%q, %q) = %d %s, %v; reference wants %d %s",
					amount, currency, got.Minor, got.Currency, err, want, currency)
			}
			data, err := got.MarshalJSON()
			if err != nil {
				t.Fatalf("MarshalJSON(%d %s): %v", got.Minor, got.Currency, err)
			}
			var decoded Money
			if err := decoded.UnmarshalJSON(data); err != nil || decoded != got {
				t.Fatalf("JSON round trip %d %s -> %s -> %d %s, %v",
					got.Minor, got.Currency, data, decoded.Minor, decoded.Currency, err)
			}
			return
		}
		if err == nil {
			t.Fatalf("Parse(%q, %q) accepted an input the reference rejects: %d %s",
				amount, currency, got.Minor, got.Currency)
		}
	})
}

type rateInput struct {
	minor int64
	rate  string
}

var rateSeeds = []rateInput{
	{minor: 800000, rate: "0.07"},
	{minor: -5, rate: "0.1"},
	{minor: 25, rate: "0.1"},
	{minor: 250, rate: "0.25"},
	{minor: 1000, rate: "0.375"},
	{minor: 1, rate: "0.00000000001"},
	{minor: 0, rate: "0"},
	{minor: math.MaxInt64, rate: "1"},
}

func FuzzMulRate(f *testing.F) {
	for _, seed := range rateSeeds {
		f.Add(seed.minor, seed.rate)
	}
	for _, seed := range []rateInput{
		{minor: math.MaxInt64, rate: "2"},
		{minor: 1, rate: "1/2"},
		{minor: 1, rate: ""},
	} {
		f.Add(seed.minor, seed.rate)
	}

	f.Fuzz(func(t *testing.T, minor int64, rate string) {
		m := Money{Minor: minor, Currency: "MXN"}
		want, valid := referenceMulRate(minor, rate)
		got, err := m.MulRate(rate, HalfUp)
		if valid {
			if err != nil || got.Minor != want || got.Currency != m.Currency {
				t.Fatalf("MulRate(%d, %q) = %d %s, %v; reference wants %d MXN",
					minor, rate, got.Minor, got.Currency, err, want)
			}
			return
		}
		if err == nil {
			t.Fatalf("MulRate(%d, %q) accepted an input the reference rejects: %d %s",
				minor, rate, got.Minor, got.Currency)
		}
	})
}
