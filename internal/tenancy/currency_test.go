package tenancy

import (
	"errors"
	"testing"
)

func TestNormalizeCurrency(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    string
		wantErr bool
	}{
		{name: "uppercase", input: "MXN", want: "MXN"},
		{name: "lowercase and spaces", input: "  mxn  ", want: "MXN"},
		{name: "zero exponent", input: "jpy", want: "JPY"},
		{name: "three decimals", input: "KWD", want: "KWD"},
		{name: "empty", input: "", wantErr: true},
		{name: "short", input: "MX", wantErr: true},
		{name: "long", input: "MXNN", wantErr: true},
		{name: "unknown well formed", input: "ZZZ", wantErr: true},
		{name: "no minor unit", input: "XAU", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeCurrency(tt.input)
			if tt.wantErr {
				if !errors.Is(err, ErrInvalidOrganization) {
					t.Fatalf("normalizeCurrency(%q) error = %v, want ErrInvalidOrganization", tt.input, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("normalizeCurrency(%q) = %q, %v; want %q", tt.input, got, err, tt.want)
			}
		})
	}
}
