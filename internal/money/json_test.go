package money

import (
	"encoding/json"
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
)

func TestMarshalJSON(t *testing.T) {
	tests := []struct {
		name    string
		money   Money
		want    string
		wantErr error
	}{
		{name: "two decimals", money: Money{Minor: 6000, Currency: "MXN"}, want: `{"amount":"60.00","currency":"MXN"}`},
		{name: "zero exponent", money: Money{Minor: 6000, Currency: "JPY"}, want: `{"amount":"6000","currency":"JPY"}`},
		{name: "three decimals", money: Money{Minor: 5, Currency: "KWD"}, want: `{"amount":"0.005","currency":"KWD"}`},
		{name: "zero", money: Money{Minor: 0, Currency: "MXN"}, want: `{"amount":"0.00","currency":"MXN"}`},
		{name: "negative", money: Money{Minor: -1, Currency: "MXN"}, want: `{"amount":"-0.01","currency":"MXN"}`},
		{name: "unknown currency", money: Money{Minor: 1, Currency: "ABC"}, wantErr: ErrUnknownCurrency},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, err := json.Marshal(tt.money)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("MarshalJSON error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("MarshalJSON error = %v", err)
			}
			if string(data) != tt.want {
				t.Fatalf("MarshalJSON = %s, want %s", data, tt.want)
			}
		})
	}
}

func TestUnmarshalJSON(t *testing.T) {
	var got Money
	if err := json.Unmarshal([]byte(`{"amount":"60.00","currency":"MXN"}`), &got); err != nil {
		t.Fatalf("UnmarshalJSON error = %v", err)
	}
	if got != (Money{Minor: 6000, Currency: "MXN"}) {
		t.Fatalf("UnmarshalJSON = %+v, want 6000 MXN", got)
	}

	// Large rejected values must not be copied before the decoder rejects the
	// field. These inputs are ~1 MiB but hit the early key/type checks.
	largeArray := "[" + strings.Repeat("0,", 1<<19) + "0]"
	tests := []struct {
		name    string
		body    string
		wantErr error
		anyErr  bool
	}{
		{name: "number amount", body: `{"amount":60.00,"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "null amount", body: `{"amount":null,"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "missing amount", body: `{"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "missing currency", body: `{"amount":"60.00"}`, wantErr: ErrInvalidAmount},
		{name: "unknown currency", body: `{"amount":"60.00","currency":"ABC"}`, wantErr: ErrUnknownCurrency},
		{name: "oversized currency", body: `{"amount":"1.00","currency":"USDX"}`, wantErr: ErrUnknownCurrency},
		{name: "escaped oversized currency", body: `{"amount":"1.00","currency":"\u0055\u0053\u0044\u0058"}`, wantErr: ErrUnknownCurrency},
		{name: "extra decimals", body: `{"amount":"1.230","currency":"USD"}`, wantErr: ErrInvalidAmount},
		{name: "duplicate amount", body: `{"amount":"100.00","amount":"1.00","currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "duplicate currency", body: `{"amount":"1.00","currency":"MXN","currency":"USD"}`, wantErr: ErrInvalidAmount},
		{name: "escaped duplicate amount", body: `{"amount":"1.00","am\u006funt":"2.00","currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "unknown field", body: `{"amount":"1.00","currency":"MXN","extra":1}`, wantErr: ErrInvalidAmount},
		{name: "array instead of object", body: `[]`, wantErr: ErrInvalidAmount},
		{name: "null object", body: `null`, wantErr: ErrInvalidAmount},
		{name: "object amount", body: `{"amount":{},"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "large unknown field", body: `{"amount":"1.00","currency":"MXN","extra":` + largeArray + `}`, wantErr: ErrInvalidAmount},
		{name: "large amount array", body: `{"amount":` + largeArray + `,"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "huge amount number", body: `{"amount":` + strings.Repeat("9", 1<<20) + `,"currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "huge amount string", body: `{"amount":"` + strings.Repeat("9", 1<<20) + `","currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "huge root number", body: strings.Repeat("9", 1<<20), wantErr: ErrInvalidAmount},
		{name: "huge root string", body: `"` + strings.Repeat("9", 1<<20) + `"`, wantErr: ErrInvalidAmount},
		{name: "huge key", body: `{"` + strings.Repeat("k", 1<<20) + `":"1.00","currency":"MXN"}`, wantErr: ErrInvalidAmount},
		{name: "huge whitespace and key", body: `{` + strings.Repeat(" ", 1<<20) + `"` + strings.Repeat("k", 1<<20) + `":"1.00","currency":"MXN"}`, wantErr: ErrInvalidAmount},
		// encoding/json rejects malformed input before calling UnmarshalJSON,
		// so the sentinel does not survive this path.
		{name: "malformed JSON", body: `{"amount":`, anyErr: true},
		{name: "trailing JSON", body: `{"amount":"1.00","currency":"MXN"} {}`, anyErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := Money{Minor: 1, Currency: "USD"}
			err := json.Unmarshal([]byte(tt.body), &m)
			if tt.anyErr {
				if err == nil {
					t.Fatal("UnmarshalJSON accepted malformed JSON")
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Fatalf("UnmarshalJSON error = %v, want %v", err, tt.wantErr)
			}
			if m != (Money{Minor: 1, Currency: "USD"}) {
				t.Fatalf("UnmarshalJSON mutated the receiver on error: %+v", m)
			}
		})
	}
}

func TestUnmarshalJSONCurrencyErrorClass(t *testing.T) {
	tests := []struct {
		name string
		body string
		want error
	}{
		// A well-formed code that does not fit the three-byte buffer must be
		// classified like Parse: it is unknown, not malformed.
		{name: "plain oversized code", body: `{"amount":"1.00","currency":"USDX"}`, want: ErrUnknownCurrency},
		{name: "escaped oversized code", body: `{"amount":"1.00","currency":"\u0055\u0053\u0044\u0058"}`, want: ErrUnknownCurrency},
		// A broken escape is malformed even when the code would not fit.
		{name: "malformed escaped code", body: `{"amount":"1.00","currency":"USDX\uZZZZ"}`, want: ErrInvalidAmount},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m Money
			err := m.UnmarshalJSON([]byte(tt.body))
			if !errors.Is(err, tt.want) {
				t.Fatalf("UnmarshalJSON error = %v, want %v", err, tt.want)
			}
			if m != (Money{}) {
				t.Fatalf("UnmarshalJSON mutated the receiver on error: %+v", m)
			}
		})
	}
}

func TestUnmarshalJSONLargeRejectionsUseBoundedMemory(t *testing.T) {
	space := strings.Repeat(" ", 1<<20)
	cases := []struct {
		name string
		body []byte
	}{
		{
			name: "padding and key",
			body: []byte(`{` + space + `"` + strings.Repeat("k", 1<<20) + `":"1.00","currency":"MXN"}`),
		},
		{
			name: "amount number",
			body: []byte(`{"amount":` + strings.Repeat("9", 1<<20) + `,"currency":"MXN"}`),
		},
		{
			name: "amount string",
			body: []byte(`{"amount":"` + strings.Repeat("9", 1<<20) + `","currency":"MXN"}`),
		},
		{
			name: "unknown field",
			body: []byte(`{"amount":"1.00","currency":"MXN","extra":[` + strings.Repeat("0,", 1<<19) + `0]}`),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var m Money
			if err := m.UnmarshalJSON(tc.body); !errors.Is(err, ErrInvalidAmount) {
				t.Fatalf("setup error = %v, want ErrInvalidAmount", err)
			}
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			const runs = 5
			for i := 0; i < runs; i++ {
				if err := m.UnmarshalJSON(tc.body); !errors.Is(err, ErrInvalidAmount) {
					t.Fatalf("run %d error = %v, want ErrInvalidAmount", i, err)
				}
			}
			runtime.ReadMemStats(&after)
			allocated := after.TotalAlloc - before.TotalAlloc
			// The old decoder grew its buffer with the input (about 12 MiB for
			// this case). A bounded parser stays far below this threshold.
			const limit = 1 << 20
			if allocated > limit {
				t.Fatalf("allocated %d bytes for %d rejections; want <= %d", allocated, runs, limit)
			}
		})
	}
}

func TestUnmarshalJSONSemanticRejectionsUseBoundedMemory(t *testing.T) {
	for _, body := range []string{
		`{"amount":"1.00","currency":"ZZZ"}`,
		`{"amount":"1.234","currency":"MXN"}`,
		`{"amount":"92233720368547758.08","currency":"MXN"}`,
	} {
		t.Run(body, func(t *testing.T) {
			var m Money
			if err := m.UnmarshalJSON([]byte(body)); err == nil {
				t.Fatal("accepted invalid money")
			}
			runtime.GC()
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			const runs = 5
			for i := 0; i < runs; i++ {
				if err := m.UnmarshalJSON([]byte(body)); err == nil {
					t.Fatal("accepted invalid money")
				}
			}
			runtime.ReadMemStats(&after)
			if allocated := after.TotalAlloc - before.TotalAlloc; allocated > 4<<10 {
				t.Fatalf("allocated %d bytes for %d semantic rejections; want <= 4 KiB", allocated, runs)
			}
		})
	}
}

func TestUnmarshalJSONRejectsMalformedStructure(t *testing.T) {
	for _, body := range []string{
		`{"amount":"1.00" "currency":"MXN"}`,
		`{"amount":"1.00","currency":"MXN",}`,
		`{"amount":"1.00","currency":"MXN"`,
		`{"amount":,"currency":"MXN"}`,
	} {
		var m Money
		if err := m.UnmarshalJSON([]byte(body)); !errors.Is(err, ErrInvalidAmount) {
			t.Errorf("UnmarshalJSON(%s) error = %v, want ErrInvalidAmount", body, err)
		}
	}
}

func TestUnmarshalJSONDecodesEscapes(t *testing.T) {
	body := []byte(`{"am\u006funt":"\u0031.00","currency":"M\u0058N"}`)
	var got Money
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("UnmarshalJSON escaped document: %v", err)
	}
	if got != (Money{Minor: 100, Currency: "MXN"}) {
		t.Fatalf("UnmarshalJSON escaped document = %+v, want 100 MXN", got)
	}
}

func TestUnmarshalJSONRejectsTrailingScalar(t *testing.T) {
	var m Money
	body := []byte(`{"amount":"1.00","currency":"MXN"} ` + strings.Repeat("9", 1<<20))
	if err := m.UnmarshalJSON(body); !errors.Is(err, ErrInvalidAmount) {
		t.Fatalf("trailing scalar error = %v, want ErrInvalidAmount", err)
	}
	if m != (Money{}) {
		t.Fatalf("trailing scalar mutated the receiver: %+v", m)
	}
}

func TestUnmarshalJSONAcceptsWhitespace(t *testing.T) {
	// Whitespace padding is valid JSON and must not be rejected by an
	// arbitrary document size limit.
	pad := strings.Repeat(" ", 600)
	body := []byte("{" + pad + `"amount": "1.00",` + pad + `"currency": "MXN"` + pad + "}")
	var got Money
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("UnmarshalJSON padded document: %v", err)
	}
	if got != (Money{Minor: 100, Currency: "MXN"}) {
		t.Fatalf("UnmarshalJSON padded document = %+v, want 100 MXN", got)
	}
}

func TestUnmarshalJSONAcceptsLargeWhitespace(t *testing.T) {
	pad := strings.Repeat(" ", 1<<20)
	body := []byte("{" + pad + `"amount": "1.00",` + pad + `"currency": "MXN"` + pad + "}")
	var got Money
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("UnmarshalJSON large padding: %v", err)
	}
	if got != (Money{Minor: 100, Currency: "MXN"}) {
		t.Fatalf("UnmarshalJSON large padding = %+v, want 100 MXN", got)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	values := []Money{
		{Minor: 0, Currency: "MXN"},
		{Minor: 6000, Currency: "MXN"},
		{Minor: -1, Currency: "MXN"},
		{Minor: 6000, Currency: "JPY"},
		{Minor: 5, Currency: "KWD"},
		{Minor: math.MinInt64, Currency: "MXN"},
	}
	for _, want := range values {
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatalf("MarshalJSON(%+v): %v", want, err)
		}
		var got Money
		if err := json.Unmarshal(data, &got); err != nil {
			t.Fatalf("UnmarshalJSON(%s): %v", data, err)
		}
		if got != want {
			t.Fatalf("round trip %s = %+v, want %+v", data, got, want)
		}
	}
}
