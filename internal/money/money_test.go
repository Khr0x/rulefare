package money

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		name     string
		amount   string
		currency string
		want     int64
		wantErr  error
	}{
		{name: "two decimals", amount: "60.00", currency: "MXN", want: 6000},
		{name: "integer amount", amount: "60", currency: "MXN", want: 6000},
		{name: "one decimal", amount: "60.0", currency: "MXN", want: 6000},
		{name: "smallest unit", amount: "0.01", currency: "MXN", want: 1},
		{name: "negative smallest unit", amount: "-0.01", currency: "MXN", want: -1},
		{name: "explicit plus", amount: "+1.50", currency: "USD", want: 150},
		{name: "F0 gross amount", amount: "8000.00", currency: "MXN", want: 800000},
		{name: "zero exponent currency", amount: "1000", currency: "JPY", want: 1000},
		{name: "three decimal currency", amount: "7.123", currency: "KWD", want: 7123},
		{name: "four decimal currency", amount: "0.6000", currency: "UYW", want: 6000},
		{name: "maximum int64", amount: "92233720368547758.07", currency: "MXN", want: math.MaxInt64},
		{name: "minimum int64", amount: "-92233720368547758.08", currency: "MXN", want: math.MinInt64},

		{name: "extra decimals", amount: "1.234", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "decimals for zero exponent", amount: "1.2", currency: "JPY", wantErr: ErrInvalidAmount},
		{name: "empty", amount: "", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "trailing point", amount: "1.", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "leading point", amount: ".50", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "leading space", amount: " 1.00", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "comma separator", amount: "1,00", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "sign only", amount: "-", currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "too long", amount: strings.Repeat("9", maxAmountLength+1), currency: "MXN", wantErr: ErrInvalidAmount},
		{name: "unknown currency", amount: "1.00", currency: "ABC", wantErr: ErrUnknownCurrency},
		{name: "lowercase currency", amount: "1.00", currency: "mxn", wantErr: ErrUnknownCurrency},
		{name: "positive overflow", amount: "92233720368547758.08", currency: "MXN", wantErr: ErrOverflow},
		{name: "negative overflow", amount: "-92233720368547758.09", currency: "MXN", wantErr: ErrOverflow},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Parse(tt.amount, tt.currency)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("Parse(%q, %q) error = %v, want %v", tt.amount, tt.currency, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Parse(%q, %q) error = %v", tt.amount, tt.currency, err)
			}
			if got.Minor != tt.want || got.Currency != tt.currency {
				t.Fatalf("Parse(%q, %q) = %+v, want %d %s", tt.amount, tt.currency, got, tt.want, tt.currency)
			}
		})
	}
}

func TestString(t *testing.T) {
	tests := []struct {
		amount   string
		currency string
		want     string
	}{
		{amount: "60.00", currency: "MXN", want: "60.00 MXN"},
		{amount: "0.005", currency: "KWD", want: "0.005 KWD"},
		{amount: "1000", currency: "JPY", want: "1000 JPY"},
		{amount: "-0.01", currency: "MXN", want: "-0.01 MXN"},
		{amount: "-92233720368547758.08", currency: "MXN", want: "-92233720368547758.08 MXN"},
	}
	for _, tt := range tests {
		t.Run(tt.amount, func(t *testing.T) {
			m, err := Parse(tt.amount, tt.currency)
			if err != nil {
				t.Fatalf("Parse(%q, %q): %v", tt.amount, tt.currency, err)
			}
			if got := m.String(); got != tt.want {
				t.Fatalf("String() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestAddAndSub(t *testing.T) {
	mxn := func(minor int64) Money { return Money{Minor: minor, Currency: "MXN"} }

	sum, err := mxn(100).Add(mxn(250))
	if err != nil || sum != mxn(350) {
		t.Fatalf("Add = %+v, %v; want 350 MXN", sum, err)
	}
	sum, err = mxn(-100).Add(mxn(250))
	if err != nil || sum != mxn(150) {
		t.Fatalf("Add negative = %+v, %v; want 150 MXN", sum, err)
	}
	if _, err := mxn(math.MaxInt64).Add(mxn(1)); !errors.Is(err, ErrOverflow) {
		t.Fatalf("Add overflow error = %v, want ErrOverflow", err)
	}
	if _, err := mxn(math.MinInt64).Add(mxn(-1)); !errors.Is(err, ErrOverflow) {
		t.Fatalf("Add underflow error = %v, want ErrOverflow", err)
	}

	difference, err := mxn(250).Sub(mxn(100))
	if err != nil || difference != mxn(150) {
		t.Fatalf("Sub = %+v, %v; want 150 MXN", difference, err)
	}
	difference, err = mxn(-100).Sub(mxn(250))
	if err != nil || difference != mxn(-350) {
		t.Fatalf("Sub negative = %+v, %v; want -350 MXN", difference, err)
	}
	if _, err := mxn(math.MaxInt64).Sub(mxn(-1)); !errors.Is(err, ErrOverflow) {
		t.Fatalf("Sub overflow error = %v, want ErrOverflow", err)
	}
	if _, err := mxn(math.MinInt64).Sub(mxn(1)); !errors.Is(err, ErrOverflow) {
		t.Fatalf("Sub underflow error = %v, want ErrOverflow", err)
	}

	usd := Money{Minor: 1, Currency: "USD"}
	if _, err := mxn(1).Add(usd); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("Add mixed currencies error = %v, want ErrCurrencyMismatch", err)
	}
	if _, err := mxn(1).Sub(usd); !errors.Is(err, ErrCurrencyMismatch) {
		t.Fatalf("Sub mixed currencies error = %v, want ErrCurrencyMismatch", err)
	}
}

func TestMulRate(t *testing.T) {
	tests := []struct {
		name     string
		minor    int64
		currency string
		rate     string
		want     int64
		wantErr  error
	}{
		{name: "F0 seven percent", minor: 800000, currency: "MXN", rate: "0.07", want: 56000},
		{name: "half up positive", minor: 5, currency: "MXN", rate: "0.1", want: 1},
		{name: "half up negative", minor: -5, currency: "MXN", rate: "0.1", want: -1},
		{name: "half up above", minor: 25, currency: "MXN", rate: "0.1", want: 3},
		{name: "half up below negative", minor: -25, currency: "MXN", rate: "0.1", want: -3},
		{name: "round down below half", minor: 15, currency: "MXN", rate: "0.1", want: 2},
		{name: "round down negative", minor: -15, currency: "MXN", rate: "0.1", want: -2},
		{name: "binary-friendly exact half", minor: 4, currency: "MXN", rate: "0.125", want: 1},
		{name: "zero exponent currency", minor: 100, currency: "JPY", rate: "0.07", want: 7},
		{name: "three decimal currency half", minor: 5, currency: "KWD", rate: "0.1", want: 1},
		{name: "rate with more than nine decimals", minor: 1000000, currency: "MXN", rate: "0.1234567890123", want: 123457},
		{name: "tiny rate rounds to zero", minor: 1, currency: "MXN", rate: "0.00000000001", want: 0},
		{name: "tiny negative rate rounds to zero", minor: 1, currency: "MXN", rate: "-0.00000000001", want: 0},
		{name: "exact half", minor: 1, currency: "MXN", rate: "0.5", want: 1},
		{name: "exact negative half", minor: 1, currency: "MXN", rate: "-0.5", want: -1},
		{name: "zero amount", minor: 0, currency: "MXN", rate: "0.07", want: 0},
		{name: "maximum int64", minor: math.MaxInt64, currency: "MXN", rate: "1", want: math.MaxInt64},
		{name: "minimum int64", minor: math.MinInt64, currency: "MXN", rate: "1", want: math.MinInt64},
		{name: "minimum int64 negated", minor: math.MinInt64, currency: "MXN", rate: "-1", wantErr: ErrOverflow},
		{name: "overflow", minor: math.MaxInt64, currency: "MXN", rate: "2", wantErr: ErrOverflow},

		{name: "empty rate", minor: 1, currency: "MXN", rate: "", wantErr: ErrInvalidRate},
		{name: "not a number", minor: 1, currency: "MXN", rate: "abc", wantErr: ErrInvalidRate},
		{name: "two points", minor: 1, currency: "MXN", rate: "1.2.3", wantErr: ErrInvalidRate},
		{name: "fraction notation", minor: 1, currency: "MXN", rate: "1/2", wantErr: ErrInvalidRate},
		{name: "exponent notation", minor: 1, currency: "MXN", rate: "1e3", wantErr: ErrInvalidRate},
		{name: "leading space", minor: 1, currency: "MXN", rate: " 1", wantErr: ErrInvalidRate},
		{name: "trailing space", minor: 1, currency: "MXN", rate: "1 ", wantErr: ErrInvalidRate},
		{name: "leading point", minor: 1, currency: "MXN", rate: ".5", wantErr: ErrInvalidRate},
		{name: "trailing point", minor: 1, currency: "MXN", rate: "5.", wantErr: ErrInvalidRate},
		{name: "double sign", minor: 1, currency: "MXN", rate: "++1", wantErr: ErrInvalidRate},
		{name: "too long", minor: 1, currency: "MXN", rate: strings.Repeat("9", maxRateLength+1), wantErr: ErrInvalidRate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := Money{Minor: tt.minor, Currency: tt.currency}.MulRate(tt.rate, HalfUp)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("MulRate(%q) error = %v, want %v", tt.rate, err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("MulRate(%q) error = %v", tt.rate, err)
			}
			if got.Minor != tt.want || got.Currency != tt.currency {
				t.Fatalf("MulRate(%q) = %+v, want %d %s", tt.rate, got, tt.want, tt.currency)
			}
		})
	}
}

func TestOperationsRejectInvalidCurrency(t *testing.T) {
	tests := []struct {
		name string
		op   func() (Money, error)
	}{
		{
			name: "add invalid currency",
			op: func() (Money, error) {
				return (Money{Minor: 1, Currency: "ZZZ"}).Add(Money{Minor: 1, Currency: "ZZZ"})
			},
		},
		{
			name: "add empty currency",
			op: func() (Money, error) {
				return (Money{Minor: 1}).Add(Money{Minor: 1})
			},
		},
		{
			name: "add invalid other",
			op: func() (Money, error) {
				return (Money{Minor: 1, Currency: "MXN"}).Add(Money{Minor: 1, Currency: "ZZZ"})
			},
		},
		{
			name: "sub invalid currency",
			op: func() (Money, error) {
				return (Money{Minor: 1, Currency: "ZZZ"}).Sub(Money{Minor: 1, Currency: "ZZZ"})
			},
		},
		{
			name: "mul rate invalid currency",
			op: func() (Money, error) {
				return (Money{Minor: 100, Currency: "ZZZ"}).MulRate("0.07", HalfUp)
			},
		},
		{
			name: "mul rate empty currency",
			op: func() (Money, error) {
				return (Money{Minor: 100}).MulRate("0.07", HalfUp)
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := tt.op(); !errors.Is(err, ErrUnknownCurrency) {
				t.Fatalf("error = %v, want ErrUnknownCurrency", err)
			}
		})
	}
}

func TestMulRateRejectsUnknownRoundingMode(t *testing.T) {
	_, err := Money{Minor: 100, Currency: "MXN"}.MulRate("0.07", RoundingMode(1))
	if !errors.Is(err, ErrUnsupportedRounding) {
		t.Fatalf("MulRate rounding error = %v, want ErrUnsupportedRounding", err)
	}
}

func TestNewAndValidate(t *testing.T) {
	m, err := New(6000, "MXN")
	if err != nil || m != (Money{Minor: 6000, Currency: "MXN"}) {
		t.Fatalf("New = %+v, %v", m, err)
	}
	if _, err := New(6000, "ABC"); !errors.Is(err, ErrUnknownCurrency) {
		t.Fatalf("New unknown currency error = %v, want ErrUnknownCurrency", err)
	}
	if err := (Money{Minor: 6000, Currency: "USD"}).Validate(); err != nil {
		t.Fatalf("Validate supported currency: %v", err)
	}
	if err := (Money{Currency: "XAU"}).Validate(); !errors.Is(err, ErrUnknownCurrency) {
		t.Fatalf("Validate unsupported currency error = %v, want ErrUnknownCurrency", err)
	}
}
