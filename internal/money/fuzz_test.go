package money

import (
	"math"
	"math/big"
	"testing"
)

func FuzzMoneyParse(f *testing.F) {
	for _, seed := range []struct {
		amount   string
		currency string
	}{
		{"60.00", "MXN"},
		{"8000.00", "MXN"},
		{"-0.01", "USD"},
		{"1000", "JPY"},
		{"7.123", "KWD"},
		{"1.234", "MXN"},
		{"", "MXN"},
		{"1.00", "ABC"},
	} {
		f.Add(seed.amount, seed.currency)
	}
	f.Fuzz(func(t *testing.T, amount, currency string) {
		m, err := Parse(amount, currency)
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

func FuzzMulRate(f *testing.F) {
	for _, seed := range []struct {
		minor int64
		rate  string
	}{
		{800000, "0.07"},
		{-5, "0.1"},
		{25, "0.1"},
		{1, "0.00000000001"},
		{math.MaxInt64, "2"},
		{0, "0"},
		{1, "1/2"},
		{1, ""},
	} {
		f.Add(seed.minor, seed.rate)
	}
	f.Fuzz(func(t *testing.T, minor int64, rate string) {
		m := Money{Minor: minor, Currency: "MXN"}
		got, err := m.MulRate(rate, HalfUp)
		if err != nil {
			return
		}
		value, ok := new(big.Rat).SetString(rate)
		if !ok {
			t.Fatalf("MulRate accepted rate %q that big.Rat rejects", rate)
		}
		product := new(big.Rat).Mul(new(big.Rat).SetInt64(minor), value)
		want, ok := new(big.Int).SetString(product.FloatString(0), 10)
		if !ok || !want.IsInt64() {
			t.Fatalf("MulRate(%d, %q) returned %d for an out-of-range result", minor, rate, got.Minor)
		}
		if got.Minor != want.Int64() || got.Currency != m.Currency {
			t.Fatalf("MulRate(%d, %q) = %+v; big.Rat says %d MXN", minor, rate, got, want.Int64())
		}
	})
}
