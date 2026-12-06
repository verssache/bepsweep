package money

import (
	"math/big"
	"testing"
)

func TestParseIsExactAboveFloat53(t *testing.T) {
	// 1234567.123456789012345678 is far beyond float64's ~15 significant digits.
	const in = "1234567.123456789012345678"
	v, err := Parse(in)
	if err != nil {
		t.Fatalf("Parse(%q) error = %v", in, err)
	}
	want := "1234567123456789012345678"
	if v.String() != want {
		t.Fatalf("Parse(%q) = %s, want %s", in, v.String(), want)
	}
	if got := FormatFull(v); got != in {
		t.Fatalf("FormatFull round-trip = %q, want %q", got, in)
	}
}

func TestParseRejectsAmbiguousInput(t *testing.T) {
	cases := []string{"", "-1", "1.1234567890123456789", "1.2.3", "abc", "1e18"}
	for _, in := range cases {
		if _, err := Parse(in); err == nil {
			t.Fatalf("Parse(%q) expected error", in)
		}
	}
}

func TestParseEdgeShapes(t *testing.T) {
	cases := map[string]string{
		"1":                    "1000000000000000000",
		".5":                   "500000000000000000",
		"1.":                   "1000000000000000000",
		"0.000000000000000001": "1",
		"007.10":               "7100000000000000000",
	}
	for in, want := range cases {
		got, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q) error = %v", in, err)
		}
		if got.String() != want {
			t.Fatalf("Parse(%q) = %s, want %s", in, got.String(), want)
		}
	}
}

func TestFormatFixedTruncatesNeverRoundsUp(t *testing.T) {
	v := MustParse("0.999")
	if got := FormatFixed(v, 2); got != "0.99" {
		t.Fatalf("FormatFixed = %q, want 0.99", got)
	}
	if got := Format(v); got != "0.99" {
		t.Fatalf("Format = %q, want 0.99", got)
	}
}

func TestToDBRoundTripKeepsSign(t *testing.T) {
	for _, in := range []string{"0", "1", "123456789012345678901234567890"} {
		v, err := FromDB(in)
		if err != nil {
			t.Fatalf("FromDB(%q) error = %v", in, err)
		}
		if ToDB(v) != in {
			t.Fatalf("round trip %q -> %q", in, ToDB(v))
		}
	}
	neg := new(big.Int).Neg(MustParse("1.5"))
	if got := ToDB(neg); got != "-1500000000000000000" {
		t.Fatalf("negative ToDB = %q", got)
	}
}

func TestBpsTruncates(t *testing.T) {
	// 1 USDT * 250 bps = 0.025 USDT = 25e15 wei.
	if got := Bps(MustParse("1"), 250); got.String() != "25000000000000000" {
		t.Fatalf("Bps = %s", got.String())
	}
	if got := Bps(big.NewInt(3), 3333); got.String() != "0" {
		t.Fatalf("Bps truncation = %s", got.String())
	}
}
