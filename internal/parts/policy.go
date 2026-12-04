package parts

// Policies that the spec lists as undecided (api-spec.md section 9) live in
// this file, so each can be changed in one place.

import (
	"github.com/team6083/partbook/internal/apierr"
)

// Defaults of new parts (spec section 9, A8): trackingMode quantity,
// isPurchaseable true, every other flag false. A status of a new part is
// always active.
const (
	DefaultTrackingMode   = TrackingQuantity
	DefaultIsTemplate     = false
	DefaultIsVirtual      = false
	DefaultIsPurchaseable = true
	DefaultIsAssembly     = false
)

// MaxNameLen is the longest part name (spec section 3).
const MaxNameLen = 200

// BlockWritesOnMissingRequired is the policy of spec section 9, A1 (and 4.2):
// a part that lacks a value for a required parameter is still written; the
// read model only reports it in missingParameters. Setting it to true would
// need the write paths to refuse such parts (not implemented: it is a
// documented switch for the owner's decision, not a feature).
const BlockWritesOnMissingRequired = false

// checkVariant applies the template/variant rules of spec section 9, A2 (one
// level only; the variant's category equals its template's) to part p in its
// final state. tmpl is the part p.VariantOfID points at, nil when p has no
// variantOfId. Every violation is 409 invalid_variant. A target that does not
// exist is not handled here (it is a 400 field error found when loading it).
func checkVariant(p *Part, tmpl *Part) error {
	if p.VariantOfID == nil {
		return nil
	}
	switch {
	case p.IsTemplate:
		return apierr.InvalidVariant("a template part cannot itself be a variant (variants have one level)")
	case *p.VariantOfID == p.ID:
		return apierr.InvalidVariant("a part cannot be a variant of itself")
	case tmpl == nil || !tmpl.IsTemplate:
		return apierr.InvalidVariant("variantOfId must point to a part with isTemplate true")
	case tmpl.CategoryID != p.CategoryID:
		return apierr.InvalidVariant("a variant must have the same category as its template part")
	}
	return nil
}

// errTemplateHasVariants is the A2 rule for a template part that still has
// variants: it cannot stop being a template (spec 4.2) or change category
// (spec 4.3).
func errTemplateHasVariants(what string) error {
	return apierr.InvalidVariant("a template part that still has variants cannot " + what)
}
