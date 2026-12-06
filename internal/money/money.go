// Package money holds exact integer arithmetic for on-chain amounts.
//
// Every amount in this system is an unsigned integer count of the token's
// smallest unit (wei for an 18-decimal ERC-20). float64 must never touch a
// stored value: 2^53 wei is only 0.009 USDT, so anything above that silently
// loses precision.
package money

import (
	"errors"
	"fmt"
	"math/big"
	"strings"
)

// Decimals is the number of decimal places of the settlement token (USDT on BSC).
const Decimals = 18

var unit = new(big.Int).Exp(big.NewInt(10), big.NewInt(Decimals), nil)

var (
	ErrEmpty          = errors.New("amount is empty")
	ErrNegative       = errors.New("amount must not be negative")
	ErrTooManyDecimal = errors.New("amount has more decimal places than supported")
	ErrInvalid        = errors.New("amount is not a valid decimal")
)

// Unit returns 10^Decimals (1 whole token) as a fresh big.Int.
func Unit() *big.Int { return new(big.Int).Set(unit) }

// Zero returns a fresh zero value.
func Zero() *big.Int { return new(big.Int) }

// FromInt64 converts a whole-token count to base units.
func FromInt64(whole int64) *big.Int {
	return new(big.Int).Mul(big.NewInt(whole), unit)
}

// Parse converts a human decimal string ("12.5", "0.000001") into base units.
// It is exact and rejects more than Decimals fractional digits.
func Parse(s string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, ErrEmpty
	}
	if strings.HasPrefix(s, "-") {
		return nil, ErrNegative
	}
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}

	whole, frac, hasFrac := strings.Cut(s, ".")
	if whole == "" {
		whole = "0"
	}
	if hasFrac {
		frac = strings.TrimRight(frac, "0")
	}
	if len(frac) > Decimals {
		return nil, ErrTooManyDecimal
	}
	if !isDigits(whole) || (hasFrac && frac != "" && !isDigits(frac)) {
		return nil, ErrInvalid
	}

	w, ok := new(big.Int).SetString(whole, 10)
	if !ok {
		return nil, ErrInvalid
	}
	out := new(big.Int).Mul(w, unit)
	if frac != "" {
		f, ok := new(big.Int).SetString(frac, 10)
		if !ok {
			return nil, ErrInvalid
		}
		scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(Decimals-len(frac))), nil)
		out.Add(out, f.Mul(f, scale))
	}
	return out, nil
}

// MustParse is Parse for configuration defaults and tests.
func MustParse(s string) *big.Int {
	v, err := Parse(s)
	if err != nil {
		panic(fmt.Sprintf("money.MustParse(%q): %v", s, err))
	}
	return v
}

// FromDB parses the canonical integer string produced by ToDB.
func FromDB(s string) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, ErrEmpty
	}
	if strings.HasPrefix(s, "-") {
		v, ok := new(big.Int).SetString(s, 10)
		if !ok {
			return nil, ErrInvalid
		}
		return v, nil
	}
	if !isDigits(s) {
		return nil, ErrInvalid
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok {
		return nil, ErrInvalid
	}
	return v, nil
}

// ToDB renders a value for a NUMERIC column. Amounts are passed as text with an
// explicit ::numeric cast so no float ever appears in the query path.
func ToDB(v *big.Int) string {
	if v == nil {
		return "0"
	}
	return v.String()
}

// Format renders v with exactly two decimals, truncating (never rounding money up).
func Format(v *big.Int) string {
	return formatFixed(v, 2)
}

// FormatFixed renders v with exactly n decimals, truncating.
func FormatFixed(v *big.Int, n int) string {
	if n <= 0 {
		return truncateWhole(v)
	}
	return formatFixed(v, n)
}

// FormatFull renders the exact amount with trailing zeros trimmed, keeping at
// least two fractional digits for readability.
func FormatFull(v *big.Int) string {
	if v == nil {
		return "0.00"
	}
	neg := v.Sign() < 0
	abs := new(big.Int).Abs(v)
	whole := new(big.Int).Quo(abs, unit)
	frac := new(big.Int).Rem(abs, unit)

	fracStr := fmt.Sprintf("%0*s", Decimals, frac.String())
	fracStr = strings.TrimRight(fracStr, "0")
	for len(fracStr) < 2 {
		fracStr += "0"
	}
	out := whole.String() + "." + fracStr
	if neg {
		out = "-" + out
	}
	return out
}

func formatFixed(v *big.Int, n int) string {
	if v == nil {
		return "0." + strings.Repeat("0", n)
	}
	neg := v.Sign() < 0
	abs := new(big.Int).Abs(v)
	whole := new(big.Int).Quo(abs, unit)
	frac := new(big.Int).Rem(abs, unit)

	digits := fmt.Sprintf("%0*s", Decimals, frac.String())[:n]
	out := whole.String()
	if n > 0 {
		out += "." + digits
	}
	if neg {
		out = "-" + out
	}
	return out
}

func truncateWhole(v *big.Int) string {
	if v == nil {
		return "0"
	}
	return new(big.Int).Quo(v, unit).String()
}

// Bps returns amount*bps/10000, truncated toward zero.
func Bps(amount *big.Int, bps int64) *big.Int {
	if amount == nil {
		return Zero()
	}
	out := new(big.Int).Mul(amount, big.NewInt(bps))
	return out.Quo(out, big.NewInt(10000))
}

// Positive reports whether v > 0.
func Positive(v *big.Int) bool { return v != nil && v.Sign() > 0 }

// Equal reports whether a and b hold the same value, treating nil as zero.
func Equal(a, b *big.Int) bool {
	if a == nil {
		a = Zero()
	}
	if b == nil {
		b = Zero()
	}
	return a.Cmp(b) == 0
}

// Add returns a+b as a fresh value.
func Add(a, b *big.Int) *big.Int {
	out := new(big.Int)
	if a != nil {
		out.Add(out, a)
	}
	if b != nil {
		out.Add(out, b)
	}
	return out
}

// Sub returns a-b as a fresh value (may be negative for liability math).
func Sub(a, b *big.Int) *big.Int {
	out := new(big.Int)
	if a != nil {
		out.Add(out, a)
	}
	if b != nil {
		out.Sub(out, b)
	}
	return out
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
