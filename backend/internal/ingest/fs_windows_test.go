package ingest

import "testing"

func TestWindowsLegacyStamp(t *testing.T) {
	raw := [24]byte{0: 7, 4: 1, 8: 5, 16: 1}
	if got := legacyStamp(raw, 3, 111); got != "(4294967303, 18446744073709551621, 3, 111, None)" {
		t.Fatal(got)
	}
}
