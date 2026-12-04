package domain

import (
	"sort"
	"strings"
)

// Binding is one row of categoryParameters: a template a category binds and
// whether it is required there.
type Binding struct {
	TemplateID string
	Required   bool
}

// Level is one category of the ancestor chain with its own bindings.
type Level struct {
	CategoryID string
	Bindings   []Binding
}

// Effective is one entry of a category's effective parameter list.
type Effective struct {
	TemplateID string
	Required   bool
	// DefinedIn is the topmost category of the chain that bound the template.
	DefinedIn string
	// RequiredSetIn is the deepest category of the chain with a row for the
	// template; its required flag is the effective one.
	RequiredSetIn string
	// Own is true when the last category of the chain (the category itself)
	// has its own row for the template.
	Own bool
}

// EffectiveParameters applies the bindings of a category chain, root first
// and the category itself last (spec 4.2): a lower level may add templates
// or change required of an inherited one, never remove one.
//
// Order: by depth of DefinedIn (root first), then template name compared
// case-insensitively, then name, then id, so the result is deterministic and
// reads top-down. names maps template id to name; a missing entry sorts as an
// empty name. Phase 4 reuses this to get the effective templates of a part's
// category.
func EffectiveParameters(chain []Level, names map[string]string) []Effective {
	type state struct {
		eff   Effective
		depth int
	}
	byID := map[string]*state{}
	var order []*state
	for depth, lvl := range chain {
		last := depth == len(chain)-1
		for _, b := range lvl.Bindings {
			s, ok := byID[b.TemplateID]
			if !ok {
				s = &state{depth: depth, eff: Effective{TemplateID: b.TemplateID, DefinedIn: lvl.CategoryID}}
				byID[b.TemplateID] = s
				order = append(order, s)
			}
			s.eff.Required = b.Required
			s.eff.RequiredSetIn = lvl.CategoryID
			if last {
				s.eff.Own = true
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := order[i], order[j]
		if a.depth != b.depth {
			return a.depth < b.depth
		}
		na, nb := names[a.eff.TemplateID], names[b.eff.TemplateID]
		if la, lb := strings.ToLower(na), strings.ToLower(nb); la != lb {
			return la < lb
		}
		if na != nb {
			return na < nb
		}
		return a.eff.TemplateID < b.eff.TemplateID
	})
	out := make([]Effective, len(order))
	for i, s := range order {
		out[i] = s.eff
	}
	return out
}
