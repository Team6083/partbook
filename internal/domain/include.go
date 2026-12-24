package domain

import "strings"

// Include reports whether raw, the comma-separated include query parameter of
// a list endpoint, asks for allowed, the one value that endpoint has. An empty
// raw asks for nothing; any other element is a field error on include.
func Include(f *FieldErrors, raw, allowed string) bool {
	if raw == "" {
		return false
	}
	for _, e := range strings.Split(raw, ",") {
		if e != allowed {
			f.Add("include", FieldInvalid, "allowed values: "+allowed)
			return false
		}
	}
	return true
}
