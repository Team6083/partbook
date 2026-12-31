package search

import (
	"bytes"
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// MaxText is the most bytes a search text can have. It leaves most of the
// 16 MiB that MongoDB allows a document to the rest of the part.
const MaxText = 4 << 20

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
// The names of a company are in it once, however many numbers are of it, and
// come last. Segments that would make the text longer than MaxText are left
// out, and truncated is true.
func text(p partDoc, inherited []value, numbers []partNumber, companies map[bson.ObjectID]company) (s string, truncated bool) {
	segments := []string{Normalize(p.Name)}
	size := len(segments[0])
	add := func(s string) {
		n := Normalize(s)
		if n == "" || truncated {
			return
		}
		if size+1+len(n) > MaxText {
			truncated = true
			return
		}
		size += 1 + len(n)
		segments = append(segments, n)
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
	}
	seen := map[bson.ObjectID]bool{}
	for _, n := range numbers {
		if seen[n.CompanyID] {
			continue
		}
		seen[n.CompanyID] = true
		c := companies[n.CompanyID]
		add(c.Name)
		for _, a := range c.Aliases {
			add(a)
		}
	}
	return strings.Join(segments, "\n"), truncated
}
