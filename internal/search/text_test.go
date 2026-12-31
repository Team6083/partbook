package search

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
)

// The name comes first, own values win over inherited ones, a company with
// several numbers is there once and empty segments are dropped.
func TestText(t *testing.T) {
	first, second, co := bson.ObjectID{1}, bson.ObjectID{2}, bson.ObjectID{3}
	mm, sku := "mm", "S 1"
	got, truncated := text(
		partDoc{Name: "A b", Parameters: []value{{TemplateID: first, Value: "5", Unit: &mm}}},
		[]value{{TemplateID: second, Value: "Red"}, {TemplateID: first, Value: "9", Unit: &mm}},
		[]partNumber{{CompanyID: co, MPN: "M-1"}, {CompanyID: co, SKU: &sku}, {CompanyID: co}},
		map[bson.ObjectID]company{co: {Name: "Co", Aliases: []string{"C.o"}}},
	)
	if want := "ab\n5mm\nred\nm1\ns1\nco\nc.o"; got != want || truncated {
		t.Errorf("text = %q, want %q", got, want)
	}
	if got, _ := text(partDoc{Name: "-"}, nil, nil, nil); got != "" {
		t.Errorf("text of an empty name = %q", got)
	}
}

// Many numbers of a company with many aliases repeat none of its names, and a
// text that is too long all the same ends at a whole segment.
func TestTextSize(t *testing.T) {
	alias := strings.Repeat("a", 100)
	co := company{ID: bson.NewObjectID(), Name: "Co", Aliases: slices.Repeat([]string{alias}, 20)}
	companies := map[bson.ObjectID]company{co.ID: co}
	var numbers []partNumber
	for i := range 3000 {
		numbers = append(numbers, partNumber{CompanyID: co.ID, MPN: fmt.Sprintf("M%d", i)})
	}
	if got, truncated := text(partDoc{Name: "p"}, nil, numbers, companies); truncated || len(got) > 50_000 {
		t.Errorf("one company: %d bytes, truncated %v", len(got), truncated)
	}

	for i := range numbers {
		co.ID = bson.NewObjectID()
		companies[co.ID] = co
		numbers[i].CompanyID = co.ID
	}
	got, truncated := text(partDoc{Name: "p"}, nil, numbers, companies)
	if !truncated || len(got) > MaxText || len(got) < MaxText-200 {
		t.Errorf("many companies: %d bytes, truncated %v", len(got), truncated)
	}
	if !strings.HasPrefix(got, "p\nm0\n") || !strings.Contains(got, "\nm2999\n") || !strings.HasSuffix(got, "\n"+alias) && !strings.HasSuffix(got, "\nco") {
		t.Error("the text misses a number or ends within a segment")
	}
}

// The error of a write names its part and keeps its labels, which the retry of
// the transaction needs.
func TestNamePart(t *testing.T) {
	ids := []bson.ObjectID{bson.NewObjectID(), bson.NewObjectID()}
	err := namePart(mongo.BulkWriteException{
		WriteErrors: []mongo.BulkWriteError{{WriteError: mongo.WriteError{Index: 1, Message: "too large"}}},
		Labels:      []string{"TransientTransactionError"},
	}, ids)
	if !strings.Contains(err.Error(), ids[1].Hex()) || strings.Contains(err.Error(), ids[0].Hex()) {
		t.Errorf("error = %v", err)
	}
	var labeled mongo.LabeledError
	if !errors.As(err, &labeled) || !labeled.HasErrorLabel("TransientTransactionError") {
		t.Errorf("no label: %v", err)
	}
}
