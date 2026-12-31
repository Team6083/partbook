package parts

import (
	"context"
	"fmt"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/units"
)

// ParameterInput is one own parameter value in a PartCreate.
type ParameterInput struct {
	TemplateID string  `json:"templateId"`
	Value      string  `json:"value"`
	Unit       *string `json:"unit"`
}

// PartCreate is the input of Create (POST /parts). Absent flags and
// trackingMode take the defaults of policy.go; the
// status of a new part is always active.
type PartCreate struct {
	Name         string  `json:"name"`
	Description  string  `json:"description"`
	CategoryID   string  `json:"categoryId"`
	Unit         *string `json:"unit"`
	TrackingMode *string `json:"trackingMode"`
	IsTemplate   *bool   `json:"isTemplate"`
	VariantOfID  *string `json:"variantOfId"`
	// VariantParameters are parameter template ids, for a template part only.
	VariantParameters []string         `json:"variantParameters"`
	IsVirtual         *bool            `json:"isVirtual"`
	IsPurchaseable    *bool            `json:"isPurchaseable"`
	IsAssembly        *bool            `json:"isAssembly"`
	Images            []Image          `json:"images"`
	Links             []Link           `json:"links"`
	Parameters        []ParameterInput `json:"parameters"`
}

// PartPatch is the input of Update (PATCH /parts/{id}): every field except
// status and parameters (those have their own endpoints; sending them is
// rejected by the strict decoder). Only fields that are present change;
// null clears description, unit and variantOfId and is a 400 for the rest.
type PartPatch struct {
	Version      *int                      `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Name         optional.Optional[string] `json:"name"`
	Description  optional.Optional[string] `json:"description"`
	CategoryID   optional.Optional[string] `json:"categoryId"`
	Unit         optional.Optional[string] `json:"unit"`
	TrackingMode optional.Optional[string] `json:"trackingMode"`
	IsTemplate   optional.Optional[bool]   `json:"isTemplate"`
	VariantOfID  optional.Optional[string] `json:"variantOfId"`
	// VariantParameters replaces the whole list.
	VariantParameters optional.Optional[[]string] `json:"variantParameters"`
	IsVirtual         optional.Optional[bool]     `json:"isVirtual"`
	IsPurchaseable    optional.Optional[bool]     `json:"isPurchaseable"`
	IsAssembly        optional.Optional[bool]     `json:"isAssembly"`
	// Images replaces the whole list.
	Images optional.Optional[[]Image] `json:"images"`
	// Links replaces the whole list.
	Links optional.Optional[[]Link] `json:"links"`
}

// ParameterPut is the input of SetParameter (PUT /parts/{id}/parameters/{templateId}).
type ParameterPut struct {
	Version *int    `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Value   *string `json:"value"`
	Unit    *string `json:"unit"`
}

// parseObjectID records a field error for an id that is not valid hex.
func parseObjectID(f *domain.FieldErrors, field, raw, what string) (bson.ObjectID, bool) {
	id, ok := catalog.ParseID(raw)
	if !ok {
		f.Add(field, domain.FieldInvalid, "not a valid "+what+" id")
	}
	return id, ok
}

// normalizeUnit validates a part unit input: "" is invalid (use null) and
// the canonical symbol is returned. Unknown units are 400 unknown_unit,
// returned after field errors.
func normalizeUnit(f *domain.FieldErrors, raw *string) (canon *string, unitErr error) {
	if raw == nil {
		return nil, nil
	}
	if *raw == "" {
		f.Add("unit", domain.FieldInvalid, "must not be empty; use null for no unit")
		return nil, nil
	}
	c, err := units.Normalize(*raw)
	if err != nil {
		return nil, domain.MapUnitsError(err)
	}
	return &c, nil
}

// loadRef loads the document a new reference points at and locks it for the
// transaction (store.LockReferenced). found is false when it does not exist.
func loadRef[T any](ctx context.Context, s *Service, k store.Kind, id bson.ObjectID) (doc T, found bool, err error) {
	doc, err = store.Load[T](ctx, s.st, k, id)
	if err == nil {
		err = s.st.LockReferenced(ctx, k, id)
	}
	if isNotFound(err) {
		var zero T
		return zero, false, nil
	}
	if err != nil {
		var zero T
		return zero, false, err
	}
	return doc, true, nil
}

// setParameter inserts or replaces the own value of its template, keeping
// the list sorted by templateId.
func (p *Part) setParameter(v Parameter) {
	for i := range p.Parameters {
		if p.Parameters[i].TemplateID == v.TemplateID {
			p.Parameters[i] = v
			return
		}
	}
	p.Parameters = append(p.Parameters, v)
	slices.SortFunc(p.Parameters, func(a, b Parameter) int { return slices.Compare(a.TemplateID[:], b.TemplateID[:]) })
}

// ParameterSpec is a parameter of a PartCreate whose value is not yet
// checked against its template. Index is its position in the input.
type ParameterSpec struct {
	Index      int
	TemplateID bson.ObjectID
	Value      string
	Unit       *string
}

// BuildPart validates in as far as that needs no other document and returns
// the part it describes, without parameter values: those are returned as specs
// for SetValue. It reads and writes nothing. Both are returned even with an
// error, so that a caller can go on checking them.
func BuildPart(in PartCreate) (*Part, []ParameterSpec, error) {
	var f domain.FieldErrors
	domain.Name(&f, "name", in.Name, MaxNameLen)
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	var cat bson.ObjectID
	var variantOf *bson.ObjectID
	if in.CategoryID == "" {
		f.Add("categoryId", domain.FieldRequired, "the category is required")
	} else if id, ok := parseObjectID(&f, "categoryId", in.CategoryID, "category"); ok {
		cat = id
	}
	if in.VariantOfID != nil {
		if id, ok := parseObjectID(&f, "variantOfId", *in.VariantOfID, "part"); ok {
			variantOf = &id
		}
	}
	tracking := DefaultTrackingMode
	if in.TrackingMode != nil {
		tracking = *in.TrackingMode
		if !validTrackingMode(tracking) {
			f.Add("trackingMode", domain.FieldInvalid, "must be one of serialized, quantity, packaged")
		}
	}
	unit, unitErr := normalizeUnit(&f, in.Unit)
	var specs []ParameterSpec
	seen := map[bson.ObjectID]bool{}
	for i, p := range in.Parameters {
		field := fmt.Sprintf("parameters[%d]", i)
		tid, ok := parseObjectID(&f, field+".templateId", p.TemplateID, "template")
		if !ok {
			continue
		}
		if seen[tid] {
			f.Add(field+".templateId", domain.FieldDuplicate, "template listed more than once")
			continue
		}
		seen[tid] = true
		specs = append(specs, ParameterSpec{i, tid, p.Value, p.Unit})
	}
	checkImages(&f, in.Images)
	checkLinks(&f, in.Links)
	flag := func(v *bool, def bool) bool {
		if v == nil {
			return def
		}
		return *v
	}
	isTemplate := flag(in.IsTemplate, DefaultIsTemplate)
	listed := parseList(&f, in.VariantParameters)
	if len(listed) > 0 && !isTemplate {
		f.Add("variantParameters", domain.FieldInvalid, msgNotTemplate)
	}
	for _, sp := range specs {
		if isTemplate && slices.Contains(listed, sp.TemplateID) {
			f.Add(fmt.Sprintf("parameters[%d].templateId", sp.Index), domain.FieldInvalid, msgListedValue)
		}
	}
	p := &Part{
		Name: in.Name, Description: in.Description, CategoryID: cat, Unit: unit, TrackingMode: tracking,
		IsTemplate: isTemplate, VariantOfID: variantOf, VariantParameters: listed,
		IsVirtual: flag(in.IsVirtual, DefaultIsVirtual), IsPurchaseable: flag(in.IsPurchaseable, DefaultIsPurchaseable),
		IsAssembly: flag(in.IsAssembly, DefaultIsAssembly), Status: StatusActive, Parameters: []Parameter{},
		Images: copyImages(in.Images), Links: copyLinks(in.Links),
	}
	if err := f.Err(); err != nil {
		return p, specs, err
	}
	return p, specs, unitErr
}

// SetValue checks the value of spec against its template t
// (domain.CheckValue) and stores it, with the canonical unit, on p.
func (p *Part) SetValue(spec ParameterSpec, t domain.Template) error {
	u, err := domain.CheckValue(t, spec.Value, spec.Unit)
	if err != nil {
		return err
	}
	p.setParameter(Parameter{TemplateID: spec.TemplateID, Value: spec.Value, Unit: u})
	return nil
}

// Create validates and stores a new part with its audit event and returns its
// read model.
//
// References are checked and locked (store.LockReferenced) inside the
// transaction: the category and every parameter template must exist (else 400
// field errors categoryId, variantOfId, parameters[i].templateId), the
// variant rules of policy.go apply (409 invalid_variant) and every value is
// checked against its template (domain.CheckValue; the canonical unit is
// stored). Templates outside the category's effective set are allowed.
func (s *Service) Create(ctx context.Context, actor store.Actor, in PartCreate) (*PartRead, error) {
	built, specs, err := BuildPart(in)
	if err != nil {
		return nil, err
	}
	variantOf := built.VariantOfID

	var created *Part
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		p := new(Part)
		*p = *built
		p.Parameters = []Parameter{}
		var rf domain.FieldErrors
		category, ok, err := loadRef[*catalog.Category](ctx, s, categoryKind, p.CategoryID)
		if err != nil {
			return err
		} else if !ok {
			rf.Add("categoryId", domain.FieldNotFound, "no such category")
		}
		var tmpl *Part
		if variantOf != nil {
			t, ok, err := loadRef[*Part](ctx, s, partKind, *variantOf)
			if err != nil {
				return err
			}
			if !ok {
				rf.Add("variantOfId", domain.FieldNotFound, "no such part")
			}
			tmpl = t
		}
		templates := make([]*catalog.ParameterTemplate, len(specs))
		for i, sp := range specs {
			t, ok, err := loadRef[*catalog.ParameterTemplate](ctx, s, templateKind, sp.TemplateID)
			if err != nil {
				return err
			}
			if !ok {
				rf.Add(fmt.Sprintf("parameters[%d].templateId", sp.Index), domain.FieldNotFound, "no such parameter template")
			}
			templates[i] = t
		}
		if err := rf.Err(); err != nil {
			return err
		}
		if err := CheckVariant(p, tmpl); err != nil {
			return err
		}
		if tmpl != nil {
			for _, sp := range specs {
				if !slices.Contains(tmpl.VariantParameters, sp.TemplateID) {
					rf.Add(fmt.Sprintf("parameters[%d].templateId", sp.Index), domain.FieldInvalid, msgNotListed)
				}
			}
			if err := rf.Err(); err != nil {
				return err
			}
		}
		if len(p.VariantParameters) > 0 {
			if err := s.checkListed(ctx, category, p.VariantParameters); err != nil {
				return err
			}
		}
		for i, sp := range specs {
			if err := p.SetValue(sp, templates[i].Spec()); err != nil {
				return err
			}
		}
		if err := s.st.Insert(ctx, partKind, actor, p); err != nil {
			return err
		}
		if err := search.Refresh(ctx, s.st, p.ID); err != nil {
			return err
		}
		created = p
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, created)
}

// update is store.Update of a part that also brings the search text of the
// part and of its variants up to date.
func (s *Service) update(ctx context.Context, actor store.Actor, id bson.ObjectID, version int,
	mutate func(ctx context.Context, p *Part) (store.Extra, error)) (*Part, error) {
	var updated *Part
	err := s.st.WithTransaction(ctx, func(ctx context.Context) error {
		var err error
		updated, err = store.Update(ctx, s.st, partKind, actor, id, version, mutate)
		if err != nil || updated.Version == version { // failed, or nothing changed
			return err
		}
		return search.Refresh(ctx, s.st, id)
	})
	if err != nil {
		return nil, err
	}
	return updated, nil
}

// patchInput is the validated, parsed form of a PartPatch.
type patchInput struct {
	category, variantOf *bson.ObjectID
	unit                *string
	variantParameters   []bson.ObjectID
}

func validatePatch(in PartPatch) (patchInput, error) {
	var f domain.FieldErrors
	var pi patchInput
	notNull := func(field string, set, null bool) {
		if set && null {
			f.Add(field, domain.FieldRequired, "must not be null")
		}
	}
	if in.Name.Set {
		if in.Name.Null {
			f.Add("name", domain.FieldRequired, "must not be null")
		} else {
			domain.Name(&f, "name", in.Name.Value, MaxNameLen)
		}
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	notNull("categoryId", in.CategoryID.Set, in.CategoryID.Null)
	if in.CategoryID.HasValue() {
		if id, ok := parseObjectID(&f, "categoryId", in.CategoryID.Value, "category"); ok {
			pi.category = &id
		}
	}
	notNull("trackingMode", in.TrackingMode.Set, in.TrackingMode.Null)
	if in.TrackingMode.HasValue() && !validTrackingMode(in.TrackingMode.Value) {
		f.Add("trackingMode", domain.FieldInvalid, "must be one of serialized, quantity, packaged")
	}
	notNull("isTemplate", in.IsTemplate.Set, in.IsTemplate.Null)
	notNull("isVirtual", in.IsVirtual.Set, in.IsVirtual.Null)
	notNull("isPurchaseable", in.IsPurchaseable.Set, in.IsPurchaseable.Null)
	notNull("isAssembly", in.IsAssembly.Set, in.IsAssembly.Null)
	notNull("variantParameters", in.VariantParameters.Set, in.VariantParameters.Null)
	if in.VariantParameters.HasValue() {
		pi.variantParameters = parseList(&f, in.VariantParameters.Value)
	}
	notNull("images", in.Images.Set, in.Images.Null)
	if in.Images.HasValue() {
		checkImages(&f, in.Images.Value)
	}
	notNull("links", in.Links.Set, in.Links.Null)
	if in.Links.HasValue() {
		checkLinks(&f, in.Links.Value)
	}
	if in.VariantOfID.HasValue() {
		if id, ok := parseObjectID(&f, "variantOfId", in.VariantOfID.Value, "part"); ok {
			pi.variantOf = &id
		}
	}
	var unitErr error
	if in.Unit.HasValue() {
		pi.unit, unitErr = normalizeUnit(&f, &in.Unit.Value)
	}
	if err := f.Err(); err != nil {
		return pi, err
	}
	return pi, unitErr
}

// Update applies a patch to the part id read at version and returns its read
// model.
//
// Template/variant rules (policy.go, 409 invalid_variant) are checked on the
// final state whenever categoryId, variantOfId or isTemplate changes: a
// variant keeps its template's category; a template that still has variants
// cannot set isTemplate to false or change category. Changing unit is refused
// with 409 blocked_by_dependency (the blockers are the supplier parts) when it
// would make the packUnit of an existing supplier part incompatible. Newly
// referenced categories and template parts are locked (store.LockReferenced).
func (s *Service) Update(ctx context.Context, actor store.Actor, id string, version int, in PartPatch) (*PartRead, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	pi, err := validatePatch(in)
	if err != nil {
		return nil, err
	}
	updated, err := s.update(ctx, actor, oid, version,
		func(ctx context.Context, p *Part) (store.Extra, error) {
			return nil, s.applyPatch(ctx, p, in, pi)
		})
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, updated)
}

func (s *Service) applyPatch(ctx context.Context, p *Part, in PartPatch, pi patchInput) error {
	old := *p
	if in.Name.HasValue() {
		p.Name = in.Name.Value
	}
	if in.Description.Set {
		p.Description = in.Description.Value // "" when null
	}
	if pi.category != nil {
		p.CategoryID = *pi.category
	}
	if in.Unit.Set {
		p.Unit = pi.unit // nil when null
	}
	if in.TrackingMode.HasValue() {
		p.TrackingMode = in.TrackingMode.Value
	}
	if in.IsTemplate.HasValue() {
		p.IsTemplate = in.IsTemplate.Value
	}
	if in.VariantOfID.Set {
		p.VariantOfID = pi.variantOf // nil when null
	}
	if in.VariantParameters.HasValue() {
		p.VariantParameters = pi.variantParameters
	}
	if in.IsVirtual.HasValue() {
		p.IsVirtual = in.IsVirtual.Value
	}
	if in.IsPurchaseable.HasValue() {
		p.IsPurchaseable = in.IsPurchaseable.Value
	}
	if in.IsAssembly.HasValue() {
		p.IsAssembly = in.IsAssembly.Value
	}
	if in.Images.HasValue() {
		p.Images = copyImages(in.Images.Value)
	}
	if in.Links.HasValue() {
		p.Links = copyLinks(in.Links.Value)
	}

	catChanged := p.CategoryID != old.CategoryID
	variantChanged := !sameID(p.VariantOfID, old.VariantOfID)
	templateChanged := p.IsTemplate != old.IsTemplate
	listChanged := !slices.Equal(p.VariantParameters, old.VariantParameters)

	if p.VariantOfID != nil && *p.VariantOfID == p.ID {
		return apierr.InvalidVariant("a part cannot be a variant of itself")
	}
	var f domain.FieldErrors
	if catChanged {
		if _, ok, err := loadRef[*catalog.Category](ctx, s, categoryKind, p.CategoryID); err != nil {
			return err
		} else if !ok {
			f.Add("categoryId", domain.FieldNotFound, "no such category")
		}
	}
	var tmpl *Part
	checkLink := p.VariantOfID != nil && (variantChanged || catChanged || templateChanged)
	if checkLink {
		var ok bool
		var err error
		if variantChanged {
			tmpl, ok, err = loadRef[*Part](ctx, s, partKind, *p.VariantOfID)
		} else {
			tmpl, err = store.Load[*Part](ctx, s.st, partKind, *p.VariantOfID)
			ok = err == nil
			if isNotFound(err) {
				err = nil
			}
		}
		if err != nil {
			return err
		}
		if !ok {
			f.Add("variantOfId", domain.FieldNotFound, "no such part")
		}
	}
	if err := f.Err(); err != nil {
		return err
	}
	if checkLink {
		if err := CheckVariant(p, tmpl); err != nil {
			return err
		}
	}
	if catChanged || (old.IsTemplate && !p.IsTemplate) {
		n, err := s.st.DB.Collection(store.Parts).CountDocuments(ctx, bson.D{{Key: "variantOfId", Value: p.ID}})
		if err != nil {
			return err
		}
		if n > 0 {
			if catChanged {
				return ErrTemplateHasVariants("change category")
			}
			return ErrTemplateHasVariants("set isTemplate to false")
		}
	}
	if variantChanged && tmpl != nil {
		for _, q := range p.Parameters {
			if !slices.Contains(tmpl.VariantParameters, q.TemplateID) {
				f.Add("variantOfId", domain.FieldInvalid,
					"the part has a value for parameter template "+q.TemplateID.Hex()+
						", which the template part does not list in variantParameters; clear the value first")
			}
		}
		if err := f.Err(); err != nil {
			return err
		}
	}
	if err := s.checkListPatch(ctx, p, &old, listChanged, catChanged || templateChanged); err != nil {
		return err
	}
	if !sameStr(p.Unit, old.Unit) {
		return s.checkPackUnits(ctx, p.ID, p.Unit)
	}
	return nil
}

// checkPackUnits checks that the part's new unit stays compatible with the
// packUnit of its supplier parts (a part without unit allows none). It reads
// the stored shape supplierParts{partId, packUnit}.
func (s *Service) checkPackUnits(ctx context.Context, id bson.ObjectID, unit *string) error {
	cur, err := s.st.DB.Collection(store.SupplierParts).Find(ctx,
		bson.D{{Key: "partId", Value: id}, {Key: "packUnit", Value: bson.D{{Key: "$ne", Value: nil}}}},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "packUnit", Value: 1}, {Key: "sku", Value: 1}, {Key: "url", Value: 1}}))
	if err != nil {
		return err
	}
	var sps []struct {
		store.BlockerDoc `bson:",inline"`
		PackUnit         *string `bson:"packUnit"`
	}
	if err := cur.All(ctx, &sps); err != nil {
		return err
	}
	affected := store.NewBlocker(store.TypeSupplierPart)
	for _, sp := range sps {
		if sp.PackUnit != nil && sourcing.CheckPackUnitFits(unit, *sp.PackUnit) != nil {
			affected.Add(sp.BlockerDoc)
		}
	}
	return affected.Err("the new unit is not compatible with the pack unit of existing supplier parts")
}

// SetParameter sets the part's own value for a template (PUT
// /parts/{id}/parameters/{templateId}), read at version, and returns the read
// model. The template must exist (400 field error templateId); the value is
// checked with domain.CheckValue and the canonical unit stored. The audit
// event is an update with the changes of parameters (a list sorted by
// templateId); setting the same value again writes nothing.
func (s *Service) SetParameter(ctx context.Context, actor store.Actor, id, templateID string, version int, in ParameterPut) (*PartRead, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	var f domain.FieldErrors
	tid, _ := parseObjectID(&f, "templateId", templateID, "template")
	if in.Value == nil {
		f.Add("value", domain.FieldRequired, "the value is required")
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	updated, err := s.update(ctx, actor, oid, version,
		func(ctx context.Context, p *Part) (store.Extra, error) {
			t, found, err := loadRef[*catalog.ParameterTemplate](ctx, s, templateKind, tid)
			if err != nil {
				return nil, err
			}
			if !found {
				var f domain.FieldErrors
				f.Add("templateId", domain.FieldNotFound, "no such parameter template")
				return nil, f.Err()
			}
			unit, err := domain.CheckValue(t.Spec(), *in.Value, in.Unit)
			if err != nil {
				return nil, err
			}
			v := Parameter{TemplateID: tid, Value: *in.Value, Unit: unit}
			if err := s.checkOwnValue(ctx, p, v); err != nil {
				return nil, err
			}
			p.setParameter(v)
			return nil, nil
		})
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, updated)
}

// DeleteParameter clears the part's own value for a template (DELETE
// /parts/{id}/parameters/{templateId}), read at version, and returns the read
// model; a variant then falls back to its template part's value. A value that
// is not set (or a templateId that cannot exist) is 404 not_found.
func (s *Service) DeleteParameter(ctx context.Context, actor store.Actor, id, templateID string, version int) (*PartRead, error) {
	oid, ok := catalog.ParseID(id)
	if !ok {
		return nil, apierr.NotFound("part not found")
	}
	tid, ok := catalog.ParseID(templateID)
	if !ok {
		return nil, apierr.NotFound("parameter value not found")
	}
	updated, err := s.update(ctx, actor, oid, version,
		func(ctx context.Context, p *Part) (store.Extra, error) {
			i := slices.IndexFunc(p.Parameters, func(q Parameter) bool { return q.TemplateID == tid })
			if i < 0 {
				return nil, apierr.NotFound("the part has no own value for this parameter template")
			}
			p.Parameters = slices.Delete(p.Parameters, i, i+1)
			// The value may have hidden one of the template part, which the
			// search text now takes: a change of that one at the same time
			// must conflict.
			if p.VariantOfID != nil {
				if err := s.st.LockReferenced(ctx, partKind, *p.VariantOfID); err != nil && !isNotFound(err) {
					return nil, err
				}
			}
			return nil, nil
		})
	if err != nil {
		return nil, err
	}
	return s.readOne(ctx, updated)
}
