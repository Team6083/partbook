package search

import (
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// The name comes first, own values win over inherited ones, equal segments are
// all kept and empty ones are dropped.
func TestText(t *testing.T) {
	first, second, co := bson.ObjectID{1}, bson.ObjectID{2}, bson.ObjectID{3}
	mm, sku := "mm", "S 1"
	got := text(
		partDoc{Name: "A b", Parameters: []value{{TemplateID: first, Value: "5", Unit: &mm}}},
		[]value{{TemplateID: second, Value: "Red"}, {TemplateID: first, Value: "9", Unit: &mm}},
		[]partNumber{{CompanyID: co, MPN: "M-1"}, {CompanyID: co, SKU: &sku}, {CompanyID: co}},
		map[bson.ObjectID]company{co: {Name: "Co", Aliases: []string{"C.o"}}},
	)
	if want := "ab\n5mm\nred\nm1\nco\nc.o\ns1\nco\nc.o\nco\nc.o"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
	if got := text(partDoc{Name: "-"}, nil, nil, nil); got != "" {
		t.Errorf("text of an empty name = %q", got)
	}
}
