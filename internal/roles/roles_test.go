package roles

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	tests := []struct {
		in      string
		want    List
		wantErr bool
	}{
		{in: "", want: nil},
		{in: " , ", want: nil},
		{in: "admin", want: List{{Role: "admin"}}},
		{in: " admin , partbook-api:maintainer ,", want: List{{Role: "admin"}, {Client: "partbook-api", Role: "maintainer"}}},
		{in: "a:b:c", want: List{{Client: "a", Role: "b:c"}}},
		{in: ":role", wantErr: true},
		{in: "client:", wantErr: true},
	}
	for _, tt := range tests {
		got, err := Parse(tt.in)
		if (err != nil) != tt.wantErr {
			t.Errorf("Parse(%q) err=%v wantErr=%v", tt.in, err, tt.wantErr)
			continue
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("Parse(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestMatches(t *testing.T) {
	held := Held{Realm: []string{"staff"}, Client: map[string][]string{"partbook-api": {"maintainer"}}}
	tests := []struct {
		list string
		want bool
	}{
		{"staff", true},
		{"partbook-api:maintainer", true},
		{"other, staff", true},
		{"maintainer", false},              // client role is not a realm role
		{"partbook-api:staff", false},      // realm role is not a client role
		{"other-client:maintainer", false}, // wrong client
		{"", false},
	}
	for _, tt := range tests {
		l, err := Parse(tt.list)
		if err != nil {
			t.Fatal(err)
		}
		if got := l.Matches(held); got != tt.want {
			t.Errorf("%q matches = %v, want %v", tt.list, got, tt.want)
		}
	}
}

func TestString(t *testing.T) {
	l, _ := Parse("a, c:r")
	if l.String() != "a,c:r" {
		t.Fatal(l.String())
	}
}
