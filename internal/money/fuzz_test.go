package money

import (
	"math"
	"math/big"
	"testing"
)

type parseInput struct {
	amount   string
	currency string
}

// expectedParse maps known-valid inputs to the minor units they must produce.
// The fuzz body checks this table on every iteration, not only while seeding,
// so a mutation that rejects a valid amount fails even when the fuzzer
// generates it later.
var expectedParse = map[parseInput]int64{
	{amount: "60.00", currency: "MXN"}:   6000,
	{amount: "8000.00", currency: "MXN"}: 800000,
	{amount: "-0.01", currency: "USD"}:   -1,
	{amount: "2.50", currency: "CAD"}:    250,
	{amount: "1000", currency: "JPY"}:    1000,
	{amount: "7.123", currency: "KWD"}:   7123,
	{amount: "0.6000", currency: "UYW"}:  6000,
}

func FuzzMoneyParse(f *testing.F) {
	for input := range expectedParse {
		f.Add(input.amount, input.currency)
	}
	for _, seed := range []struct {
		amount   string
		currency string
	}{
		{amount: "1.234", currency: "MXN"},
		{amount: "", currency: "MXN"},
		{amount: "1.00", currency: "ABC"},
	} {
		f.Add(seed.amount, seed.currency)
	}

	f.Fuzz(func(t *testing.T, amount, currency string) {
		want, known := expectedParse[parseInput{amount: amount, currency: currency}]
		m, err := Parse(amount, currency)
		if known && (err != nil || m.Minor != want || m.Currency != currency) {
			t.Fatalf("Parse(%q, %q) = %+v, %v; want %d %s",
				amount, currency, m, err, want, currency)
		}
		if err != nil {
			return
		}
		exponent, ok := Exponent(m.Currency)
		if !ok {
			t.Fatalf("Parse accepted unsupported currency %q", m.Currency)
		}
		text := formatMinor(m.Minor, exponent)
		again, err := Parse(text, m.Currency)
		if err != nil || again != m {
			t.Fatalf("round trip %q -> %q = %+v, %v; want %+v", amount, text, again, err, m)
		}
		data, err := m.MarshalJSON()
		if err != nil {
			t.Fatalf("MarshalJSON(%+v): %v", m, err)
		}
		var decoded Money
		if err := decoded.UnmarshalJSON(data); err != nil || decoded != m {
			t.Fatalf("JSON round trip %s = %+v, %v; want %+v", data, decoded, err, m)
		}
	})
}

type rateInput struct {
	minor int64
	rate  string
}

// expectedRate maps known-valid calculations to the expected HALF_UP result.
// The fuzz body checks this table on every iteration, not only while seeding,
// so a mutation that rejects a valid rate fails even when the fuzzer generates
// it later.
var expectedRate = map[rateInput]int64{
	{minor: 800000, rate: "0.07"}:     56000,
	{minor: -5, rate: "0.1"}:          -1,
	{minor: 25, rate: "0.1"}:          3,
	{minor: 250, rate: "0.25"}:        63,
	{minor: 1, rate: "0.00000000001"}: 0,
	{minor: 0, rate: "0"}:             0,
	{minor: math.MaxInt64, rate: "1"}: math.MaxInt64,
}

func FuzzMulRate(f *testing.F) {
	for input := range expectedRate {
		f.Add(input.minor, input.rate)
	}
	for _, seed := range []struct {
		minor int64
		rate  string
	}{
		{minor: math.MaxInt64, rate: "2"},
		{minor: 1, rate: "1/2"},
		{minor: 1, rate: ""},
	} {
		f.Add(seed.minor, seed.rate)
	}

	f.Fuzz(func(t *testing.T, minor int64, rate string) {
		m := Money{Minor: minor, Currency: "MXN"}
		want, known := expectedRate[rateInput{minor: minor, rate: rate}]
		got, err := m.MulRate(rate, HalfUp)
		if known && (err != nil || got.Minor != want || got.Currency != m.Currency) {
			t.Fatalf("MulRate(%d, %q) = %+v, %v; want %d MXN",
				minor, rate, got, err, want)
		}
		if err != nil {
			return
		}
		value, ok := new(big.Rat).SetString(rate)
		if !ok {
			t.Fatalf("MulRate accepted rate %q that big.Rat rejects", rate)
		}
		product := new(big.Rat).Mul(new(big.Rat).SetInt64(minor), value)
		exact, ok := new(big.Int).SetString(product.FloatString(0), 10)
		if !ok || !exact.IsInt64() {
			t.Fatalf("MulRate(%d, %q) returned %d for an out-of-range result", minor, rate, got.Minor)
		}
		if got.Minor != exact.Int64() || got.Currency != m.Currency {
			t.Fatalf("MulRate(%d, %q) = %+v; big.Rat says %d MXN", minor, rate, got, exact.Int64())
		}
	})
}
