package money

import (
	"encoding/json"
	"fmt"
	"unicode/utf16"
	"unicode/utf8"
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

// maxJSONValueLength bounds one raw quoted key or value before it is decoded.
// A valid amount is at most 128 bytes and remains below this limit even with
// every digit escaped, so the bound only rejects strings Parse would discard.
const maxJSONValueLength = 1024

// UnmarshalJSON decodes an amount from a string. It walks the object directly
// over data instead of using json.Decoder: whitespace is skipped in place and
// keys and values are decoded into fixed buffers, so a rejected value is never
// copied to the heap. It requires exactly amount and currency as non-null
// strings and rejects duplicate keys.
func (m *Money) UnmarshalJSON(data []byte) error {
	i := nextNonSpace(data, 0)
	if i >= len(data) || data[i] != '{' {
		return fmt.Errorf("%w: expected a JSON object", ErrInvalidAmount)
	}
	i++

	var (
		amountBuf    [maxAmountLength]byte
		amountLen    int
		currencyBuf  [3]byte
		currencyLen  int
		seenAmount   bool
		seenCurrency bool
	)
	first := true
	for {
		i = nextNonSpace(data, i)
		if i >= len(data) {
			return fmt.Errorf("%w: unterminated JSON object", ErrInvalidAmount)
		}
		if data[i] == '}' {
			i++
			break
		}
		if !first {
			if data[i] != ',' {
				return fmt.Errorf("%w: expected ',' or '}'", ErrInvalidAmount)
			}
			i = nextNonSpace(data, i+1)
			if i >= len(data) {
				return fmt.Errorf("%w: unterminated JSON object", ErrInvalidAmount)
			}
			if data[i] == '}' {
				return fmt.Errorf("%w: trailing comma", ErrInvalidAmount)
			}
		}
		if data[i] != '"' {
			return fmt.Errorf("%w: expected a JSON object key", ErrInvalidAmount)
		}
		keyEnd, ok := quotedValueEnd(data, i)
		if !ok {
			return fmt.Errorf("%w: invalid or oversized object key", ErrInvalidAmount)
		}
		var keyBuf [8]byte
		keyLen, ok := decodeJSONString(data[i:keyEnd], keyBuf[:])
		if !ok {
			return fmt.Errorf("%w: invalid or oversized object key", ErrInvalidAmount)
		}
		i = keyEnd

		var keyName string
		switch {
		case keyEquals(keyBuf[:keyLen], "amount"):
			keyName = "amount"
			if seenAmount {
				return fmt.Errorf("%w: duplicate field %q", ErrInvalidAmount, keyName)
			}
			seenAmount = true
		case keyEquals(keyBuf[:keyLen], "currency"):
			keyName = "currency"
			if seenCurrency {
				return fmt.Errorf("%w: duplicate field %q", ErrInvalidAmount, keyName)
			}
			seenCurrency = true
		default:
			return fmt.Errorf("%w: unknown field", ErrInvalidAmount)
		}

		i = nextNonSpace(data, i)
		if i >= len(data) || data[i] != ':' {
			return fmt.Errorf("%w: expected ':' after field %q", ErrInvalidAmount, keyName)
		}
		i = nextNonSpace(data, i+1)
		if i >= len(data) || data[i] != '"' {
			return fmt.Errorf("%w: field %q must be a string", ErrInvalidAmount, keyName)
		}
		valueEnd, ok := quotedValueEnd(data, i)
		if !ok {
			return fmt.Errorf("%w: field %q is too long", ErrInvalidAmount, keyName)
		}
		if keyName == "amount" {
			amountLen, ok = decodeJSONString(data[i:valueEnd], amountBuf[:])
			if !ok {
				return fmt.Errorf("%w: field %q is invalid or too long", ErrInvalidAmount, keyName)
			}
		} else {
			currencyLen, ok = decodeJSONString(data[i:valueEnd], currencyBuf[:])
			if !ok {
				return fmt.Errorf("%w: field %q is invalid or too long", ErrInvalidAmount, keyName)
			}
		}
		i = valueEnd
		first = false
	}

	if nextNonSpace(data, i) != len(data) {
		return fmt.Errorf("%w: trailing JSON data", ErrInvalidAmount)
	}
	if !seenAmount || !seenCurrency {
		return fmt.Errorf("%w: amount and currency are required", ErrInvalidAmount)
	}
	if currencyLen != len(currencyBuf) {
		return ErrUnknownCurrency
	}
	exponent, ok := currencyExponents[currencyBuf]
	if !ok {
		return ErrUnknownCurrency
	}
	minor, err := parseAmountBytes(amountBuf[:amountLen], exponent)
	if err != nil {
		return err
	}
	*m = Money{Minor: minor, Currency: string(currencyBuf[:])}
	return nil
}

func keyEquals(key []byte, name string) bool {
	if len(key) != len(name) {
		return false
	}
	for i := range key {
		if key[i] != name[i] {
			return false
		}
	}
	return true
}

// decodeJSONString decodes one quoted JSON string into dst without allocating.
// It reports false on malformed escapes, control characters or overflow.
func decodeJSONString(raw, dst []byte) (int, bool) {
	if len(raw) < 2 || raw[0] != '"' || raw[len(raw)-1] != '"' {
		return 0, false
	}
	n := 0
	for i := 1; i < len(raw)-1; i++ {
		c := raw[i]
		if c == '"' {
			return 0, false
		}
		if c == '\\' {
			i++
			if i >= len(raw)-1 {
				return 0, false
			}
			switch raw[i] {
			case '"', '\\', '/':
				c = raw[i]
			case 'b':
				c = '\b'
			case 'f':
				c = '\f'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			case 't':
				c = '\t'
			case 'u':
				r, next, ok := decodeUnicodeEscape(raw, i)
				if !ok {
					return 0, false
				}
				i = next
				var encoded [utf8.UTFMax]byte
				size := utf8.EncodeRune(encoded[:], r)
				if n+size > len(dst) {
					return 0, false
				}
				copy(dst[n:], encoded[:size])
				n += size
				continue
			default:
				return 0, false
			}
		} else if c < 0x20 {
			return 0, false
		}
		if n >= len(dst) {
			return 0, false
		}
		dst[n] = c
		n++
	}
	return n, true
}

// decodeUnicodeEscape decodes the four hex digits after a \u escape at i. An
// unpaired surrogate becomes U+FFFD, matching encoding/json.
func decodeUnicodeEscape(raw []byte, i int) (rune, int, bool) {
	if i+4 >= len(raw)-1 {
		return 0, 0, false
	}
	first, ok := hex4(raw[i+1 : i+5])
	if !ok {
		return 0, 0, false
	}
	if !utf16.IsSurrogate(rune(first)) {
		return rune(first), i + 4, true
	}
	if first < 0xD800 || first > 0xDBFF ||
		i+10 >= len(raw)-1 || raw[i+5] != '\\' || raw[i+6] != 'u' {
		return utf8.RuneError, i + 4, true
	}
	second, ok := hex4(raw[i+7 : i+11])
	if !ok || second < 0xDC00 || second > 0xDFFF {
		return utf8.RuneError, i + 4, true
	}
	return utf16.DecodeRune(rune(first), rune(second)), i + 10, true
}

func hex4(data []byte) (uint16, bool) {
	if len(data) != 4 {
		return 0, false
	}
	var value uint16
	for _, c := range data {
		value <<= 4
		switch {
		case c >= '0' && c <= '9':
			value |= uint16(c - '0')
		case c >= 'a' && c <= 'f':
			value |= uint16(c-'a') + 10
		case c >= 'A' && c <= 'F':
			value |= uint16(c-'A') + 10
		default:
			return 0, false
		}
	}
	return value, true
}

// quotedValueEnd returns the index just past the closing quote of the JSON
// string that starts at start. The scan stops after maxJSONValueLength bytes,
// so an oversized rejected string is not traversed in full.
func quotedValueEnd(data []byte, start int) (int, bool) {
	limit := start + maxJSONValueLength + 1
	if limit > len(data) {
		limit = len(data)
	}
	for i := start + 1; i < limit; i++ {
		switch data[i] {
		case '\\':
			i++ // Skip the escaped byte; \uXXXX continues as ordinary bytes.
		case '"':
			return i + 1, true
		}
	}
	return 0, false
}

func nextNonSpace(data []byte, start int) int {
	for start < len(data) && isJSONSpace(data[start]) {
		start++
	}
	return start
}

func isJSONSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r'
}
