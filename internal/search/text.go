package search

import (
	"bytes"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// What the text needs of the stored documents. This package reads them itself,
// as the packages that define them call it.
type partDoc struct {
	ID          bson.ObjectID  `bson:"_id"`
	Name        string         `bson:"name"`
	Description string         `bson:"description"`
	VariantOfID *bson.ObjectID `bson:"variantOfId"`
	Parameters  []value        `bson:"parameters"`
	SearchText  string         `bson:"searchText"`
}

type value struct {
	TemplateID bson.ObjectID `bson:"templateId"`
	Value      string        `bson:"value"`
	Unit       *string       `bson:"unit"`
}

// partNumber is a manufacturer part (mpn) or a supplier part (sku).
type partNumber struct {
	ID        bson.ObjectID `bson:"_id"`
	PartID    bson.ObjectID `bson:"partId"`
	CompanyID bson.ObjectID `bson:"companyId"`
	MPN       string        `bson:"mpn"`
	SKU       *string       `bson:"sku"`
}

type company struct {
	ID      bson.ObjectID `bson:"_id"`
	Name    string        `bson:"name"`
	Aliases []string      `bson:"aliases"`
}

// effectiveValues is the own values and, for the templates without one, those
// of the template part (as parts.Effective has them), by template id.
func effectiveValues(own, inherited []value) []value {
	out := slices.Clone(own)
	for _, v := range inherited {
		if !slices.ContainsFunc(own, func(o value) bool { return o.TemplateID == v.TemplateID }) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b value) int { return bytes.Compare(a.TemplateID[:], b.TemplateID[:]) })
	return out
}

// text is the search text of p. inherited are the values of its template part,
// numbers its manufacturer and supplier parts of any status.
//
// Equal segments are all kept: if they were merged, two transactions that each
// removed one of two equal ones would both see no change, not conflict, and
// leave the text stale.
func text(p partDoc, inherited []value, numbers []partNumber, companies map[bson.ObjectID]company) string {
	segments := []string{Normalize(p.Name)}
	add := func(s string) {
		if n := Normalize(s); n != "" {
			segments = append(segments, n)
		}
	}
	add(p.Description)
	for _, v := range effectiveValues(p.Parameters, inherited) {
		s := v.Value
		if v.Unit != nil {
			s += *v.Unit
		}
		add(s)
	}
	for _, n := range numbers {
		add(n.MPN)
		if n.SKU != nil {
			add(*n.SKU)
		}
		c := companies[n.CompanyID]
		add(c.Name)
		for _, a := range c.Aliases {
			add(a)
		}
	}
	return strings.Join(segments, "\n")
}
