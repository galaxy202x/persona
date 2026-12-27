package imports

import "testing"

// TestRegexSafetyQuantityPatterns checks the package-level quantity regexes
// (now built from compile-time constants) still parse quantities in both
// orders and keep their unit.
func TestRegexSafetyQuantityPatterns(t *testing.T) {
	if !tailQty.MatchString("牛奶 2 盒") {
		t.Fatalf("tailQty did not match %q", "牛奶 2 盒")
	}
	if !headQty.MatchString("2 盒牛奶") {
		t.Fatalf("headQty did not match %q", "2 盒牛奶")
	}

	for _, tc := range []struct {
		in    string
		title string
		qty   float64
		unit  string
	}{
		{"牛奶 2 盒", "牛奶", 2, "盒"},
		{"2 盒牛奶", "牛奶", 2, "盒"},
		{"纸巾x3", "纸巾", 3, ""},
	} {
		title, qty, unit, onlyQty := splitQty(tc.in)
		if onlyQty {
			t.Errorf("%q: unexpectedly classified as quantity-only", tc.in)
		}
		if title != tc.title {
			t.Errorf("%q: title = %q, want %q", tc.in, title, tc.title)
		}
		if qty == nil || *qty != tc.qty {
			got := 0.0
			if qty != nil {
				got = *qty
			}
			t.Errorf("%q: qty = %v, want %v", tc.in, got, tc.qty)
		}
		if unit != tc.unit {
			t.Errorf("%q: unit = %q, want %q", tc.in, unit, tc.unit)
		}
	}
}
