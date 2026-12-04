package units

import (
	"errors"
	"math/big"
	"strings"
	"testing"
)

func rat(t testing.TB, s string) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("bad rat %q", s)
	}
	return r
}

func TestParseNumberAccepts(t *testing.T) {
	tests := []struct{ in, want string }{
		{"0", "0"}, {"5", "5"}, {"-3", "-3"}, {"12.7", "127/10"}, {"-12.7", "-127/10"},
		{"0.5", "1/2"}, {"0.50", "1/2"}, {"007", "7"}, {"-0", "0"}, {"0.001", "1/1000"},
		{"1/2", "1/2"}, {"-3/8", "-3/8"}, {"6/4", "3/2"}, {"0/5", "0"}, {"7/1", "7"}, {"5/4", "5/4"},
		{"1 1/4", "5/4"}, {"-1 1/4", "-5/4"}, {"0 1/2", "1/2"}, {"12 3/8", "99/8"}, {"007 1/2", "15/2"},
		{"123456789012345678901234567890.123456789", "123456789012345678901234567890123456789/1000000000"},
	}
	for _, tt := range tests {
		got, err := ParseNumber(tt.in)
		if err != nil {
			t.Errorf("ParseNumber(%q): %v", tt.in, err)
			continue
		}
		if got.Cmp(rat(t, tt.want)) != 0 {
			t.Errorf("ParseNumber(%q) = %s, want %s", tt.in, got.RatString(), tt.want)
		}
		if err := ValidateNumber(tt.in); err != nil {
			t.Errorf("ValidateNumber(%q): %v", tt.in, err)
		}
	}
}

func TestParseNumberRejects(t *testing.T) {
	for _, in := range []string{
		"", " ", "-", ".5", "5.", "1e3", "1E3", "+3", "--1", "-+1", "1/0", "0/0", "1/-2", "-1/-2", "1/", "/2", "1//2",
		"1 1/4 ", " 1 1/4", " 1", "1 ", "1  1/4", "1\t1/4", "1 5/4", "1 4/4", "1 0/4", "1 1/0", "1 -1/4", "-1 -1/4",
		"1 1/4 1/4", "1 1", "1 .5/4", "1.5 1/4", "1 1.5/4", "1/2.5", "1.5/2", "1.2.3", "1,5", "0x10", "NaN", "Inf",
		"١٢",    // Arabic-Indic digits
		"１２",    // fullwidth digits
		"1 1/4", // no-break space
		"1/٣",   // non-ASCII denominator
		"1 ١/٤",
		"12mm", "1 mm", "\n1",
	} {
		_, err := ParseNumber(in)
		if err == nil {
			t.Errorf("ParseNumber(%q) accepted", in)
		} else if !errors.Is(err, ErrInvalidNumber) {
			t.Errorf("ParseNumber(%q) error %v does not wrap ErrInvalidNumber", in, err)
		}
		if ValidateNumber(in) == nil {
			t.Errorf("ValidateNumber(%q) accepted", in)
		}
	}
}

func TestIsPositive(t *testing.T) {
	for in, want := range map[string]bool{"1": true, "0.001": true, "1/3": true, "0": false, "0.0": false, "-1": false, "-1 1/2": false} {
		if got := IsPositive(mustParse(t, in)); got != want {
			t.Errorf("IsPositive(%s) = %v, want %v", in, got, want)
		}
	}
	if IsPositive(nil) {
		t.Error("IsPositive(nil)")
	}
}

func mustParse(t testing.TB, s string) *big.Rat {
	t.Helper()
	r, err := ParseNumber(s)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func FuzzParseNumber(f *testing.F) {
	for _, s := range []string{"1", "-1 1/4", "1/2", "0.50", "", "1 5/4", ".5", "1e3", "١", "1/0", "99999999999999999999/3"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		r, err := ParseNumber(s)
		if err != nil {
			if r != nil {
				t.Fatal("non-nil result with error")
			}
			return
		}
		// Accepted strings contain only ASCII digits and - . / space, and
		// agree with a straightforward reading of the grammar.
		for i := 0; i < len(s); i++ {
			if c := s[i]; (c < '0' || c > '9') && c != '-' && c != '.' && c != '/' && c != ' ' {
				t.Fatalf("accepted %q with byte %q", s, c)
			}
		}
		if r.Denom().Sign() <= 0 {
			t.Fatalf("bad denominator for %q", s)
		}
		if err := ValidateNumber(s); err != nil {
			t.Fatalf("Validate disagrees for %q", s)
		}
	})
}

func TestParseNumberTooLong(t *testing.T) {
	long := strings.Repeat("1", MaxNumberLen+1)
	if _, err := ParseNumber(long); !errors.Is(err, ErrInvalidNumber) {
		t.Fatalf("ParseNumber(%d digits) err = %v, want ErrInvalidNumber", len(long), err)
	}
	if _, err := ParseNumber(long[:MaxNumberLen]); err != nil {
		t.Fatalf("ParseNumber(%d digits) err = %v, want nil", MaxNumberLen, err)
	}
	if _, _, _, err := ParseQuantity(strings.Repeat("1", 10000) + " mm"); !errors.Is(err, ErrInvalidNumber) {
		t.Fatalf("ParseQuantity(long) err = %v, want ErrInvalidNumber", err)
	}
}
