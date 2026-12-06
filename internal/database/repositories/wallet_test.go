package repositories

import "testing"

func TestNormalizeAddressLowercasesAndTrimsExactAddress(t *testing.T) {
	got := NormalizeAddress("  0xAbC1230000000000000000000000000000000000  ")
	want := "0xabc1230000000000000000000000000000000000"
	if got != want {
		t.Fatalf("NormalizeAddress() = %q, want %q", got, want)
	}
}
