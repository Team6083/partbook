package catalog

import (
	"context"
	"errors"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/store"
)

var templateKind = store.Kind{
	Collection: store.ParameterTemplates, ObjectType: store.TypeParameterTemplate, Label: "parameter template",
	DuplicateFields: []string{"name"},
}

// ParameterTemplate is a document of the parameterTemplates collection.
type ParameterTemplate struct {
	store.Meta  `bson:",inline"`
	Name        string   `bson:"name"`
	Description string   `bson:"description"`
	Type        string   `bson:"type"`
	Unit        *string  `bson:"unit"`    // canonical symbol; number only
	Choices     []string `bson:"choices"` // choice only
}

// TemplateView is the API representation of a parameter template.
type TemplateView struct {
	store.MetaView
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Unit        *string  `json:"unit"`
	Choices     []string `json:"choices"`
}

// TemplateUsage says how much a template is used (GET /parameter-templates/{id}).
type TemplateUsage struct {
	// CategoryCount is the number of categories with a direct binding.
	CategoryCount int64 `json:"categoryCount"`
	// PartCount is the number of parts whose own stored parameters contain it.
	PartCount int64 `json:"partCount"`
}

// View returns the API representation.
func (t *ParameterTemplate) View() TemplateView {
	ch := t.Choices
	if ch == nil {
		ch = []string{}
	}
	return TemplateView{
		MetaView: t.Meta.View(), Name: t.Name, Description: t.Description, Type: t.Type, Unit: t.Unit, Choices: ch,
	}
}

// AuditView implements store.Doc.
func (t *ParameterTemplate) AuditView() any { return t.View() }

// Spec returns the part of the template that decides which values are valid.
// Parts pass it to domain.CheckValue.
func (t *ParameterTemplate) Spec() domain.Template {
	d := domain.Template{Type: domain.TemplateType(t.Type), Choices: t.Choices}
	if t.Unit != nil {
		d.Unit = *t.Unit
	}
	return d
}

// TemplateCreate is the input of CreateTemplate (POST /parameter-templates).
type TemplateCreate struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Type        string   `json:"type"`
	Unit        *string  `json:"unit"`
	Choices     []string `json:"choices"`
}

// TemplatePatch is the input of UpdateTemplate. Only fields that are present
// change; "unit": null and "choices": null clear them. The resulting template
// must be valid as a whole, so changing type from number to text also needs
// "unit": null.
type TemplatePatch struct {
	Version     *int                        `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Name        optional.Optional[string]   `json:"name"`
	Description optional.Optional[string]   `json:"description"`
	Type        optional.Optional[string]   `json:"type"`
	Unit        optional.Optional[string]   `json:"unit"`
	Choices     optional.Optional[[]string] `json:"choices"`
}

// ListTemplates returns every template sorted by name (case insensitive)
// then id.
func (s *Service) ListTemplates(ctx context.Context) ([]*ParameterTemplate, error) {
	cur, err := s.st.DB.Collection(store.ParameterTemplates).Find(ctx, bson.D{},
		options.Find().SetSort(bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}}).
			SetCollation(&options.Collation{Locale: "en", Strength: 2}))
	if err != nil {
		return nil, err
	}
	var out []*ParameterTemplate
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []*ParameterTemplate{}
	}
	return out, nil
}

// GetTemplate returns one template; an id that is not valid hex is a 404.
func (s *Service) GetTemplate(ctx context.Context, id string) (*ParameterTemplate, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("parameter template not found")
	}
	return store.Load[*ParameterTemplate](ctx, s.st, templateKind, oid)
}

// TemplateUsage counts the categories binding the template directly and the
// parts holding a value for it.
func (s *Service) TemplateUsage(ctx context.Context, id bson.ObjectID) (TemplateUsage, error) {
	cats, err := s.st.DB.Collection(store.CategoryParameters).CountDocuments(ctx, bson.D{{Key: "templateId", Value: id}})
	if err != nil {
		return TemplateUsage{}, err
	}
	parts, err := s.st.DB.Collection(store.Parts).CountDocuments(ctx, bson.D{{Key: "parameters.templateId", Value: id}})
	if err != nil {
		return TemplateUsage{}, err
	}
	return TemplateUsage{CategoryCount: cats, PartCount: parts}, nil
}

// BuildTemplate validates in and returns the template it describes. It reads
// and writes nothing. The template is returned even with an error, so that a
// caller can go on checking it.
func BuildTemplate(in TemplateCreate) (*ParameterTemplate, error) {
	var f domain.FieldErrors
	domain.Name(&f, "name", in.Name, domain.MaxNameLen)
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	spec := domain.Template{Type: domain.TemplateType(in.Type), Choices: in.Choices}
	if in.Unit != nil {
		spec.Unit = *in.Unit
		if spec.Unit == "" {
			f.Add("unit", domain.FieldInvalid, "must not be empty; use null for no unit")
		}
	}
	t := &ParameterTemplate{Name: in.Name, Description: in.Description}
	checked, err := checkSpec(&f, spec)
	if err != nil {
		t.applySpec(spec)
		return t, err
	}
	t.applySpec(checked)
	return t, nil
}

// CreateTemplate validates and stores a new template.
func (s *Service) CreateTemplate(ctx context.Context, actor store.Actor, in TemplateCreate) (*ParameterTemplate, error) {
	t, err := BuildTemplate(in)
	if err != nil {
		return nil, err
	}
	if err := s.st.Insert(ctx, templateKind, actor, t); err != nil {
		return nil, err
	}
	return t, nil
}

// checkSpec runs domain.CheckTemplate and merges its field errors into f.
// It returns the combined 400 (field errors first), or the checked spec.
func checkSpec(f *domain.FieldErrors, spec domain.Template) (domain.Template, error) {
	checked, err := domain.CheckTemplate(spec)
	if err != nil {
		var ae *apierr.Error
		if errors.As(err, &ae) && ae.Code == apierr.CodeInvalidRequest {
			if fields, ok := ae.Details["fields"].([]apierr.FieldError); ok {
				for _, fe := range fields {
					f.Add(fe.Field, fe.Code, fe.Message)
				}
			}
		} else if f.Empty() {
			return domain.Template{}, err // unknown_unit
		}
	}
	if err := f.Err(); err != nil {
		return domain.Template{}, err
	}
	return checked, nil
}

// SameSpec reports whether the same values are valid under a and b.
func SameSpec(a, b domain.Template) bool {
	return a.Type == b.Type && a.Unit == b.Unit && slices.Equal(a.Choices, b.Choices)
}

func (t *ParameterTemplate) applySpec(d domain.Template) {
	t.Type = string(d.Type)
	t.Unit = nil
	if d.Unit != "" {
		u := d.Unit
		t.Unit = &u
	}
	t.Choices = d.Choices
	if t.Choices == nil {
		t.Choices = []string{}
	}
}

// UpdateTemplate applies a patch to the template id read at version.
//
// A patch that changes type, unit or choices is refused with 409
// blocked_by_dependency (the blockers are the parts) when it would make a
// value stored in a part invalid. Changing a number's unit within the same
// category (mm to in) never invalidates anything.
func (s *Service) UpdateTemplate(ctx context.Context, actor store.Actor, id string, version int, in TemplatePatch) (*ParameterTemplate, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("parameter template not found")
	}
	var f domain.FieldErrors
	if in.Name.Set {
		if in.Name.Null {
			f.Add("name", domain.FieldRequired, "must not be null")
		} else {
			domain.Name(&f, "name", in.Name.Value, domain.MaxNameLen)
		}
	}
	if in.Description.HasValue() {
		domain.Description(&f, "description", in.Description.Value, domain.MaxDescriptionLen)
	}
	if in.Type.Set && in.Type.Null {
		f.Add("type", domain.FieldRequired, "must not be null")
	}
	if in.Unit.HasValue() && in.Unit.Value == "" {
		f.Add("unit", domain.FieldInvalid, "must not be empty; use null for no unit")
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	return store.Update(ctx, s.st, templateKind, actor, oid, version,
		func(ctx context.Context, t *ParameterTemplate) (store.Extra, error) {
			if in.Name.HasValue() {
				t.Name = in.Name.Value
			}
			if in.Description.Set {
				t.Description = in.Description.Value
			}
			if !in.Type.Set && !in.Unit.Set && !in.Choices.Set {
				return nil, nil
			}
			next := t.Spec()
			if in.Type.HasValue() {
				next.Type = domain.TemplateType(in.Type.Value)
			}
			if in.Unit.Set {
				next.Unit = in.Unit.Value
			}
			if in.Choices.Set {
				next.Choices = in.Choices.Value
			}
			var f domain.FieldErrors
			checked, err := checkSpec(&f, next)
			if err != nil {
				return nil, err
			}
			if !SameSpec(t.Spec(), checked) {
				if err := s.checkStoredValues(ctx, t.ID, checked); err != nil {
					return nil, err
				}
			}
			t.applySpec(checked)
			return nil, nil
		})
}

// checkStoredValues checks that no stored part value becomes invalid under
// the new template. It reads the stored shape
// parameters[]{templateId, value, unit} of every part that has a value for
// the template.
func (s *Service) checkStoredValues(ctx context.Context, id bson.ObjectID, next domain.Template) error {
	cur, err := s.st.DB.Collection(store.Parts).Find(ctx,
		bson.D{{Key: "parameters.templateId", Value: id}},
		options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).
			SetProjection(bson.D{{Key: "name", Value: 1}, {Key: "parameters", Value: 1}}))
	if err != nil {
		return err
	}
	defer func() { _ = cur.Close(ctx) }()
	affected := store.NewBlocker(store.TypePart)
	for cur.Next(ctx) {
		var p struct {
			store.BlockerDoc `bson:",inline"`
			Parameters       []struct {
				TemplateID bson.ObjectID `bson:"templateId"`
				Value      string        `bson:"value"`
				Unit       *string       `bson:"unit"`
			} `bson:"parameters"`
		}
		if err := cur.Decode(&p); err != nil {
			return err
		}
		for _, v := range p.Parameters {
			if v.TemplateID == id && domain.ValidateValue(next, v.Value, v.Unit) != nil {
				affected.Add(p.BlockerDoc)
				break
			}
		}
	}
	if err := cur.Err(); err != nil {
		return err
	}
	return affected.Err("the change would make values stored in parts invalid")
}

// DeleteTemplate deletes the template id read at version (admin)
// with store.Delete. A template that a category still binds or that any
// part's own parameters still hold a value for is 409 blocked_by_dependency
// (the same objects TemplateUsage counts).
func (s *Service) DeleteTemplate(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("parameter template not found")
	}
	return store.Delete(ctx, s.st, templateKind, actor, oid, version, store.DeleteHooks[*ParameterTemplate]{
		Blocked: func(ctx context.Context, t *ParameterTemplate) error {
			cur, err := s.st.DB.Collection(store.CategoryParameters).Find(ctx, bson.D{{Key: "templateId", Value: t.ID}},
				options.Find().SetProjection(bson.D{{Key: "categoryId", Value: 1}}))
			if err != nil {
				return err
			}
			var rows []CategoryParameter
			if err := cur.All(ctx, &rows); err != nil {
				return err
			}
			categories := make([]bson.ObjectID, len(rows))
			for i, r := range rows {
				categories[i] = r.CategoryID
			}
			return s.st.CheckDependencies(ctx, "the parameter template is still used by categories or parts",
				store.Dependency{ObjectType: store.TypeCategory, Filter: bson.D{{Key: "_id", Value: bson.D{{Key: "$in", Value: categories}}}}},
				store.Dependency{ObjectType: store.TypePart, Filter: bson.D{{Key: "parameters.templateId", Value: t.ID}}})
		},
	})
}
