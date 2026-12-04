package money

import "testing"

func TestExponent(t *testing.T) {
	tests := []struct {
		currency string
		want     int
	}{
		{currency: "MXN", want: 2},
		{currency: "USD", want: 2},
		{currency: "EUR", want: 2},
		{currency: "JPY", want: 0},
		{currency: "KRW", want: 0},
		{currency: "CLP", want: 0},
		{currency: "UGX", want: 0},
		{currency: "BHD", want: 3},
		{currency: "KWD", want: 3},
		{currency: "OMR", want: 3},
		{currency: "TND", want: 3},
		{currency: "CLF", want: 4},
		{currency: "UYW", want: 4},
	}
	for _, tt := range tests {
		t.Run(tt.currency, func(t *testing.T) {
			got, ok := Exponent(tt.currency)
			if !ok || got != tt.want {
				t.Fatalf("Exponent(%q) = %d, %v; want %d, true", tt.currency, got, ok, tt.want)
			}
		})
	}
}

func TestCurrencyTable(t *testing.T) {
	if len(currencies) < 160 {
		t.Fatalf("currency table has %d entries; want the ISO 4217 list", len(currencies))
	}
	for code, exponent := range currencies {
		if len(code) != 3 {
			t.Errorf("currency %q does not have three letters", code)
		}
		for i := 0; i < len(code); i++ {
			if code[i] < 'A' || code[i] > 'Z' {
				t.Errorf("currency %q is not uppercase ASCII", code)
				break
			}
		}
		if exponent < 0 || exponent > 4 {
			t.Errorf("currency %q exponent = %d; want 0..4", code, exponent)
		}
	}
}

func TestIsCurrencyRejectsInvalidCodes(t *testing.T) {
	for _, code := range []string{
		"", "mxn", "MXN ", " MX", "MX", "MXNX",
		"ABC", "ZZZ", // well formed but not assigned
		"XAU", "XDR", "XTS", "XXX", // no minor unit
	} {
		if IsCurrency(code) {
			t.Errorf("IsCurrency(%q) = true, want false", code)
		}
	}
	for _, code := range []string{"MXN", "USD", "EUR", "JPY", "KWD"} {
		if !IsCurrency(code) {
			t.Errorf("IsCurrency(%q) = false, want true", code)
		}
	}
}
