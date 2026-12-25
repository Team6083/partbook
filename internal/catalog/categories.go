package catalog

import (
	"context"
	"slices"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo/options"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/store"
)

var categoryKind = store.Kind{
	Collection: store.Categories, ObjectType: store.TypeCategory, Label: "category",
	DuplicateFields: []string{"name"},
}

// Category is a document of the categories collection.
type Category struct {
	store.Meta  `bson:",inline"`
	ParentID    *bson.ObjectID  `bson:"parentId"`
	AncestorIDs []bson.ObjectID `bson:"ancestorIds"` // root to parent, maintained by the server
	Name        string          `bson:"name"`
	Description string          `bson:"description"`
}

// CategoryView is the API representation of a category.
type CategoryView struct {
	store.MetaView
	ParentID    *string  `json:"parentId"`
	AncestorIDs []string `json:"ancestorIds"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
}

// View returns the API representation.
func (c *Category) View() CategoryView {
	v := CategoryView{
		MetaView: c.Meta.View(), AncestorIDs: hexIDs(c.AncestorIDs), Name: c.Name, Description: c.Description,
	}
	if c.ParentID != nil {
		s := c.ParentID.Hex()
		v.ParentID = &s
	}
	return v
}

// AuditView implements store.Doc.
func (c *Category) AuditView() any { return c.View() }

// CategoryCreate is the input of CreateCategory (POST /categories).
type CategoryCreate struct {
	Name        string  `json:"name"`
	Description string  `json:"description"`
	ParentID    *string `json:"parentId"`
}

// CategoryPatch is the input of UpdateCategory (PATCH /categories/{id}).
// Only fields that are present change; "parentId": null moves the category to
// the root and "description": null clears it.
type CategoryPatch struct {
	Version     *int                      `json:"version"` // ignored by the single-object endpoints (If-Match carries the version); import update items read it
	Name        optional.Optional[string] `json:"name"`
	Description optional.Optional[string] `json:"description"`
	ParentID    optional.Optional[string] `json:"parentId"`
}

// ListCategories returns every category, flat, sorted by name (case
// insensitive) then id.
func (s *Service) ListCategories(ctx context.Context) ([]*Category, error) {
	cur, err := s.st.DB.Collection(store.Categories).Find(ctx, bson.D{},
		options.Find().SetSort(bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}}).
			SetCollation(&options.Collation{Locale: "en", Strength: 2}))
	if err != nil {
		return nil, err
	}
	var out []*Category
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	if out == nil {
		out = []*Category{}
	}
	return out, nil
}

// GetCategory returns one category; an id that is not valid hex is a 404.
func (s *Service) GetCategory(ctx context.Context, id string) (*Category, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("category not found")
	}
	return store.Load[*Category](ctx, s.st, categoryKind, oid)
}

// parentID parses a parentId input and records a field error when invalid.
func parentID(f *domain.FieldErrors, raw *string) *bson.ObjectID {
	if raw == nil {
		return nil
	}
	id, ok := ParseID(*raw)
	if !ok {
		f.Add("parentId", domain.FieldInvalid, "not a valid category id")
		return nil
	}
	return &id
}

// loadParent loads the parent category and locks it for the current
// transaction (store.LockReferenced); a missing one is the field error
// parentId (400), not a 404.
func (s *Service) loadParent(ctx context.Context, id bson.ObjectID) (*Category, error) {
	p, err := store.Load[*Category](ctx, s.st, categoryKind, id)
	if err == nil {
		// Conflict with a concurrent delete or move of the parent.
		err = s.st.LockReferenced(ctx, categoryKind, id)
	}
	if isNotFound(err) {
		var f domain.FieldErrors
		f.Add("parentId", domain.FieldNotFound, "no such category")
		return nil, f.Err()
	}
	return p, err
}

// BuildCategory validates in and returns the category it describes, without
// ancestorIds. It reads and writes nothing. The category is returned even with
// an error, so that a caller can go on checking it.
func BuildCategory(in CategoryCreate) (*Category, error) {
	var f domain.FieldErrors
	domain.Name(&f, "name", in.Name, domain.MaxNameLen)
	domain.Description(&f, "description", in.Description, domain.MaxDescriptionLen)
	pid := parentID(&f, in.ParentID)
	c := &Category{ParentID: pid, AncestorIDs: []bson.ObjectID{}, Name: in.Name, Description: in.Description}
	return c, f.Err()
}

// ErrParentCycle is the error for a parent chain that loops.
func ErrParentCycle() *apierr.Error {
	return apierr.InvalidParent("a category cannot be moved under itself or one of its descendants")
}

// CreateCategory validates and stores a new category with its audit event.
// ancestorIds is computed from the parent.
func (s *Service) CreateCategory(ctx context.Context, actor store.Actor, in CategoryCreate) (*Category, error) {
	c, err := BuildCategory(in)
	if err != nil {
		return nil, err
	}
	pid := c.ParentID
	err = s.st.WithTransaction(ctx, func(ctx context.Context) error {
		c.AncestorIDs = []bson.ObjectID{}
		if pid != nil {
			p, err := s.loadParent(ctx, *pid)
			if err != nil {
				return err
			}
			c.AncestorIDs = append(slices.Clone(p.AncestorIDs), p.ID)
		}
		return s.st.Insert(ctx, categoryKind, actor, c)
	})
	if err != nil {
		return nil, err
	}
	return c, nil
}

// UpdateCategory applies a patch to the category id read at version.
//
// Moving a category (parentId changes) rewrites ancestorIds of its whole
// subtree in the same transaction. Only the moved category gets a version bump
// and an audit event; its descendants' ancestorIds change silently (they are
// derived data, not edits by the user).
func (s *Service) UpdateCategory(ctx context.Context, actor store.Actor, id string, version int, in CategoryPatch) (*Category, error) {
	oid, ok := ParseID(id)
	if !ok {
		return nil, apierr.NotFound("category not found")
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
	var newParent *bson.ObjectID
	if in.ParentID.HasValue() {
		newParent = parentID(&f, &in.ParentID.Value)
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	return store.Update(ctx, s.st, categoryKind, actor, oid, version,
		func(ctx context.Context, c *Category) (store.Extra, error) {
			if in.Name.HasValue() {
				c.Name = in.Name.Value
			}
			if in.Description.Set {
				c.Description = in.Description.Value // "" when null
			}
			if !in.ParentID.Set {
				return nil, nil
			}
			return nil, s.move(ctx, c, newParent)
		})
}

// move sets c's parent (nil = root) and rewrites the ancestorIds of c's
// subtree. It runs inside the update transaction.
func (s *Service) move(ctx context.Context, c *Category, parent *bson.ObjectID) error {
	if sameID(c.ParentID, parent) {
		return nil
	}
	newAnc := []bson.ObjectID{}
	if parent != nil {
		p, err := s.loadParent(ctx, *parent)
		if err != nil {
			return err
		}
		if p.ID == c.ID || slices.Contains(p.AncestorIDs, c.ID) {
			return ErrParentCycle()
		}
		newAnc = append(slices.Clone(p.AncestorIDs), p.ID)
	}
	c.ParentID = parent
	c.AncestorIDs = newAnc

	subtree, err := s.subtree(ctx, c.ID)
	if err != nil {
		return err
	}
	chains := map[bson.ObjectID][]bson.ObjectID{c.ID: chainOf(c.ID, newAnc)}
	base := append(slices.Clone(newAnc), c.ID)
	rewritten := make(map[bson.ObjectID][]bson.ObjectID, len(subtree))
	for _, d := range subtree {
		i := slices.Index(d.AncestorIDs, c.ID)
		rewritten[d.ID] = append(slices.Clone(base), d.AncestorIDs[i+1:]...)
		chains[d.ID] = chainOf(d.ID, rewritten[d.ID])
	}
	if err := s.st.SetAncestorIDs(ctx, rewritten); err != nil {
		return err
	}
	return s.checkListed(ctx, chains, nil)
}

// subtree returns the descendants of the category id.
func (s *Service) subtree(ctx context.Context, id bson.ObjectID) ([]*Category, error) {
	cur, err := s.st.DB.Collection(store.Categories).Find(ctx, bson.D{{Key: "ancestorIds", Value: id}})
	if err != nil {
		return nil, err
	}
	var out []*Category
	err = cur.All(ctx, &out)
	return out, err
}

func sameID(a, b *bson.ObjectID) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// DeleteCategory deletes the category id read at version (admin)
// with store.Delete. A category that still has subcategories or parts (any
// status) is 409 blocked_by_dependency. Its own binding rows are deleted with
// it and recorded in the delete event as changes of parameters.
func (s *Service) DeleteCategory(ctx context.Context, actor store.Actor, id string, version int) error {
	oid, ok := ParseID(id)
	if !ok {
		return apierr.NotFound("category not found")
	}
	return store.Delete(ctx, s.st, categoryKind, actor, oid, version, store.DeleteHooks[*Category]{
		Blocked: func(ctx context.Context, c *Category) error {
			return s.st.CheckDependencies(ctx, "the category still has subcategories or parts",
				store.Dependency{ObjectType: store.TypeCategory, Filter: bson.D{{Key: "parentId", Value: c.ID}}},
				store.Dependency{ObjectType: store.TypePart, Filter: bson.D{{Key: "categoryId", Value: c.ID}}})
		},
		Cascade: func(ctx context.Context, c *Category) (store.Extra, error) {
			coll := s.st.DB.Collection(store.CategoryParameters)
			cur, err := coll.Find(ctx, bson.D{{Key: "categoryId", Value: c.ID}})
			if err != nil {
				return nil, err
			}
			var rows []CategoryParameter
			if err := cur.All(ctx, &rows); err != nil {
				return nil, err
			}
			if len(rows) == 0 {
				return nil, nil
			}
			before := BindingList(rows)
			if _, err := coll.DeleteMany(ctx, bson.D{{Key: "categoryId", Value: c.ID}}); err != nil {
				return nil, err
			}
			return store.Extra{"parameters": {Before: before}}, nil
		},
	})
}
