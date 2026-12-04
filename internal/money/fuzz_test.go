package money

import (
	"math"
	"math/big"
	"testing"
)

type parseSeed struct {
	amount   string
	currency string
	minor    int64
}

// validParseSeeds are known inputs that must keep parsing successfully. A
// fuzz target that silently accepts every rejection would fail while the seeds
// are checked, before mutation starts.
var validParseSeeds = []parseSeed{
	{amount: "60.00", currency: "MXN", minor: 6000},
	{amount: "8000.00", currency: "MXN", minor: 800000},
	{amount: "-0.01", currency: "USD", minor: -1},
	{amount: "1000", currency: "JPY", minor: 1000},
	{amount: "7.123", currency: "KWD", minor: 7123},
	{amount: "0.6000", currency: "UYW", minor: 6000},
}

func FuzzMoneyParse(f *testing.F) {
	for _, seed := range validParseSeeds {
		m, err := Parse(seed.amount, seed.currency)
		if err != nil || m.Minor != seed.minor || m.Currency != seed.currency {
			f.Fatalf("Parse(%q, %q) = %+v, %v; want %d %s",
				seed.amount, seed.currency, m, err, seed.minor, seed.currency)
		}
		f.Add(seed.amount, seed.currency)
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

type rateSeed struct {
	minor int64
	rate  string
	want  int64
}

// validRateSeeds are known calculations that must keep succeeding with the
// expected HALF_UP result, so an always-error MulRate cannot pass the fuzz
// target silently.
var validRateSeeds = []rateSeed{
	{minor: 800000, rate: "0.07", want: 56000},
	{minor: -5, rate: "0.1", want: -1},
	{minor: 25, rate: "0.1", want: 3},
	{minor: 1, rate: "0.00000000001", want: 0},
	{minor: 0, rate: "0", want: 0},
	{minor: math.MaxInt64, rate: "1", want: math.MaxInt64},
}

func FuzzMulRate(f *testing.F) {
	for _, seed := range validRateSeeds {
		got, err := (Money{Minor: seed.minor, Currency: "MXN"}).MulRate(seed.rate, HalfUp)
		if err != nil || got.Minor != seed.want || got.Currency != "MXN" {
			f.Fatalf("MulRate(%d, %q) = %+v, %v; want %d MXN",
				seed.minor, seed.rate, got, err, seed.want)
		}
		f.Add(seed.minor, seed.rate)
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
