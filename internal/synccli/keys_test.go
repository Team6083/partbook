package synccli

import (
	"strings"
	"testing"
)

func TestKeys(t *testing.T) {
	for in, want := range map[string]string{
		"Acme Components": "acme-components", "4.7k": "4.7k", "a_b": "a_b", "a . b": "a-b", "--x--": "x",
		"電阻": "", "電阻 10k": "10k", "data.yaml": "data-yaml",
		strings.Repeat("a", 99) + " b": strings.Repeat("a", 99),
	} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("a", 100)
	k := keySet{}
	if a, b, c := k.take(long, "x"), k.take(long, "x"), k.take("", "part-1"); a != long || b != long[:98]+"-2" || c != "part-1" {
		t.Errorf("%q %q %q", a, b, c)
	}
}
