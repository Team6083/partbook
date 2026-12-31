package parts

import (
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/domain"
	"github.com/team6083/partbook/internal/pagination"
	"github.com/team6083/partbook/internal/search"
	"github.com/team6083/partbook/internal/units"
)

// MaxLimit is the page size cap of GET /parts and GET /parts/{id}/variants.
const MaxLimit = pagination.MaxLimit

// Status filter values of GET /parts; the default is active.
const StatusAll = "all"

// Sort values of GET /parts; "param.{templateId}" is the fourth.
const (
	SortRelevance = "relevance"
	SortName      = "name"
	SortUpdatedAt = "-updatedAt"
	paramPrefix   = "param."
)

// The relevance sort computes the level of a part into levelField; levels
// count up from 0, the best, to maxLevel. See Sorter.level.
const (
	levelField = "searchLevel"
	maxLevel   = 3
)

// includeManufacturerParts is the include value of the part lists.
const includeManufacturerParts = "manufacturerParts"

// RawQuery is the syntactically valid form of the GET /parts query string.
// Template ids in the param filters and the sort are not yet checked against
// the database; Resolve does that.
type RawQuery struct {
	Q string
	// words are the normalized words of Q; with none, Q filters nothing.
	words                []string
	CategoryID           *bson.ObjectID
	IncludeSubcategories bool
	Status               string
	IsTemplate           *bool
	IsVirtual            *bool
	IsPurchaseable       *bool
	VariantOf            *bson.ObjectID
	TrackingMode         string
	MissingParameters    *bool

	Params map[bson.ObjectID]*RawParam
	// Sort is the sort as given (relevance, name, -updatedAt or
	// param.{templateId}), or the default; SortTemplate is set for the last
	// form.
	Sort         string
	SortTemplate *bson.ObjectID

	Cursor string
	Limit  int

	// IncludeManufacturerParts is include=manufacturerParts; it does not
	// affect which parts are listed.
	IncludeManufacturerParts bool
	// GroupVariants lists variants under their template part; it excludes
	// VariantOf.
	GroupVariants bool
}

// RawParam holds the values of param.{id}, param.{id}.min and param.{id}.max.
type RawParam struct{ Eq, Min, Max *string }

func fieldErr(f *domain.FieldErrors, field, code, msg string) { f.Add(field, code, msg) }

func parseBool(f *domain.FieldErrors, v url.Values, key string) *bool {
	if !v.Has(key) {
		return nil
	}
	switch v.Get(key) {
	case "true":
		t := true
		return &t
	case "false":
		t := false
		return &t
	}
	fieldErr(f, key, domain.FieldInvalid, "must be true or false")
	return nil
}

func parseID(f *domain.FieldErrors, v url.Values, key string) *bson.ObjectID {
	if !v.Has(key) {
		return nil
	}
	id, err := bson.ObjectIDFromHex(v.Get(key))
	if err != nil {
		fieldErr(f, key, domain.FieldInvalid, "not a valid id")
		return nil
	}
	return &id
}

// parseStatus reads the status filter (default active).
func parseStatus(f *domain.FieldErrors, v url.Values) string {
	if !v.Has("status") {
		return StatusActive
	}
	switch s := v.Get("status"); s {
	case StatusActive, StatusInactive, StatusAll:
		return s
	}
	fieldErr(f, "status", domain.FieldInvalid, "must be one of active, inactive, all")
	return StatusActive
}

// ParseListQuery parses and validates the query string of GET /parts.
// Malformed ids, booleans other than true/false and unknown enum values are
// a 400 invalid_request with one field error per problem. Unknown query
// parameters are ignored; parameters named param.* must follow the
// param.{templateId}[.min|.max] form.
func ParseListQuery(v url.Values) (*RawQuery, error) {
	var f domain.FieldErrors
	q := &RawQuery{Q: v.Get("q"), IncludeSubcategories: true, Sort: SortName}
	domain.QueryText(&f, "q", q.Q, MaxNameLen) // part names are the longest q matches
	q.CategoryID = parseID(&f, v, "categoryId")
	if b := parseBool(&f, v, "includeSubcategories"); b != nil {
		q.IncludeSubcategories = *b
	}
	q.Status = parseStatus(&f, v)
	q.IsTemplate = parseBool(&f, v, "isTemplate")
	q.IsVirtual = parseBool(&f, v, "isVirtual")
	q.IsPurchaseable = parseBool(&f, v, "isPurchaseable")
	q.VariantOf = parseID(&f, v, "variantOf")
	q.MissingParameters = parseBool(&f, v, "missingParameters")
	if v.Has("trackingMode") {
		q.TrackingMode = v.Get("trackingMode")
		if !validTrackingMode(q.TrackingMode) {
			fieldErr(&f, "trackingMode", domain.FieldInvalid, "must be one of serialized, quantity, packaged")
		}
	}

	keys := make([]string, 0, len(v))
	for k := range v {
		if strings.HasPrefix(k, paramPrefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		rest := strings.TrimPrefix(k, paramPrefix)
		kind := "eq"
		switch {
		case strings.HasSuffix(rest, ".min"):
			kind, rest = "min", strings.TrimSuffix(rest, ".min")
		case strings.HasSuffix(rest, ".max"):
			kind, rest = "max", strings.TrimSuffix(rest, ".max")
		}
		id, err := bson.ObjectIDFromHex(rest)
		if err != nil {
			fieldErr(&f, k, domain.FieldInvalid, "must be param.{templateId}, param.{templateId}.min or param.{templateId}.max")
			continue
		}
		if q.Params == nil {
			q.Params = map[bson.ObjectID]*RawParam{}
		}
		rp := q.Params[id]
		if rp == nil {
			rp = &RawParam{}
			q.Params[id] = rp
		}
		val := v.Get(k)
		if val == "" {
			fieldErr(&f, k, domain.FieldRequired, "must not be empty")
			continue
		}
		switch kind {
		case "min":
			rp.Min = &val
		case "max":
			rp.Max = &val
		default:
			rp.Eq = &val
		}
	}

	if v.Has("sort") {
		q.Sort = v.Get("sort")
		switch s := q.Sort; {
		case s == SortRelevance || s == SortName || s == SortUpdatedAt:
		case strings.HasPrefix(s, paramPrefix):
			id, err := bson.ObjectIDFromHex(strings.TrimPrefix(s, paramPrefix))
			if err != nil {
				fieldErr(&f, "sort", domain.FieldInvalid, "param.{templateId} needs a valid template id")
			} else {
				q.SortTemplate = &id
			}
		default:
			fieldErr(&f, "sort", domain.FieldInvalid, "must be relevance, name, -updatedAt or param.{templateId}")
		}
	}
	if b := parseBool(&f, v, "groupVariants"); b != nil && *b {
		q.GroupVariants = true
		if v.Has("variantOf") {
			fieldErr(&f, "groupVariants", domain.FieldInvalid, "cannot be combined with variantOf")
		}
	}
	q.IncludeManufacturerParts = domain.Include(&f, v.Get("include"), includeManufacturerParts)
	q.Cursor = v.Get("cursor")
	if err := f.Err(); err != nil {
		return nil, err
	}
	limit, err := pagination.ParseLimit(v, MaxLimit)
	if err != nil {
		return nil, err
	}
	q.Limit = limit
	q.words = search.Words(q.Q)
	if !v.Has("sort") && len(q.words) > 0 {
		q.Sort = SortRelevance
	}
	return q, nil
}

// ParseVariantsQuery parses the query string of GET /parts/{id}/variants:
// status (default active), include, cursor and limit; the order is by name.
func ParseVariantsQuery(v url.Values, of bson.ObjectID) (*RawQuery, error) {
	var f domain.FieldErrors
	q := &RawQuery{IncludeSubcategories: true, Sort: SortName, VariantOf: &of, Cursor: v.Get("cursor")}
	q.Status = parseStatus(&f, v)
	q.IncludeManufacturerParts = domain.Include(&f, v.Get("include"), includeManufacturerParts)
	if err := f.Err(); err != nil {
		return nil, err
	}
	limit, err := pagination.ParseLimit(v, MaxLimit)
	if err != nil {
		return nil, err
	}
	q.Limit = limit
	return q, nil
}

// TemplateInfo is what the query engine needs to know about a template.
type TemplateInfo struct {
	Type domain.TemplateType
	Unit string // canonical symbol, "" for none
}

// Quantity is a number with the unit it was written in ("" for none).
type Quantity struct {
	Val  *big.Rat
	Unit string
}

// Filter is one resolved param.{templateId} filter. For number templates the
// bounds are exact quantities; for the other types Str is an exact match.
type Filter struct {
	Template bson.ObjectID
	Type     domain.TemplateType
	Eq       *Quantity
	Min, Max *Quantity
	Str      *string
}

type sortKind int

const (
	sortName sortKind = iota
	sortRelevance
	sortUpdated
	sortParam
)

// Sorter is the resolved sort.
type Sorter struct {
	kind     sortKind
	raw      string // as given by the client, stored in cursors
	template bson.ObjectID
	typ      domain.TemplateType
	// phrase is the whole normalized q and words its words, for the relevance
	// sort.
	phrase string
	words  []string
}

// numeric reports whether param sort keys are compared as exact numbers.
func (s Sorter) numeric() bool { return s.typ == domain.TypeNumber }

// Query is a validated GET /parts query.
type Query struct {
	*RawQuery
	Filters []Filter
	Sorter  Sorter
	// matchingVariants counts the matching variants of each template part in
	// a grouped list; nil otherwise.
	matchingVariants map[bson.ObjectID]int
}

// TemplateIDs lists the templates the query refers to (filters and sort).
func (r *RawQuery) TemplateIDs() []bson.ObjectID {
	var ids []bson.ObjectID
	for id := range r.Params {
		ids = append(ids, id)
	}
	if r.SortTemplate != nil {
		ids = append(ids, *r.SortTemplate)
	}
	return ids
}

// Resolve checks the param filters and the sort against the templates they
// name and parses the filter values exactly.
//
//   - an unknown template id: 400 invalid_request;
//   - .min/.max need a number template (else 400 invalid_request);
//   - number: the value is parsed with units.ParseQuantity; a template with a
//     unit needs a unit in the filter and a template without one forbids it
//     (400 invalid_request); unknown units are 400 unknown_unit,
//     units of another category 400 incompatible_unit.
func Resolve(raw *RawQuery, templates map[bson.ObjectID]TemplateInfo) (*Query, error) {
	var f domain.FieldErrors
	var unitErr error
	q := &Query{RawQuery: raw}

	ids := make([]bson.ObjectID, 0, len(raw.Params))
	for id := range raw.Params {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].Hex() < ids[j].Hex() })
	for _, id := range ids {
		rp := raw.Params[id]
		field := paramPrefix + id.Hex()
		t, ok := templates[id]
		if !ok {
			fieldErr(&f, field, domain.FieldNotFound, "no such parameter template")
			continue
		}
		flt := Filter{Template: id, Type: t.Type}
		parse := func(key string, s *string) *Quantity {
			if s == nil {
				return nil
			}
			qty, err := parseFilterQuantity(key, *s, t)
			var fe *fieldProblem
			switch {
			case err == nil:
				return qty
			case errors.As(err, &fe):
				fieldErr(&f, key, domain.FieldInvalid, fe.msg)
			case unitErr == nil:
				unitErr = err
			}
			return nil
		}
		if t.Type == domain.TypeNumber {
			flt.Eq = parse(field, rp.Eq)
			flt.Min = parse(field+".min", rp.Min)
			flt.Max = parse(field+".max", rp.Max)
		} else {
			if rp.Min != nil {
				fieldErr(&f, field+".min", domain.FieldInvalid, "only allowed for number parameters")
			}
			if rp.Max != nil {
				fieldErr(&f, field+".max", domain.FieldInvalid, "only allowed for number parameters")
			}
			flt.Str = rp.Eq
		}
		q.Filters = append(q.Filters, flt)
	}

	q.Sorter = Sorter{raw: raw.Sort}
	switch {
	// Without words relevance is the name sort, the zero kind.
	case raw.Sort == SortRelevance && len(raw.words) > 0:
		q.Sorter.kind, q.Sorter.phrase, q.Sorter.words = sortRelevance, search.Normalize(raw.Q), raw.words
	case raw.Sort == SortUpdatedAt:
		q.Sorter.kind = sortUpdated
	case raw.SortTemplate != nil:
		t, ok := templates[*raw.SortTemplate]
		if !ok {
			fieldErr(&f, "sort", domain.FieldNotFound, "no such parameter template")
		}
		q.Sorter.kind, q.Sorter.template, q.Sorter.typ = sortParam, *raw.SortTemplate, t.Type
	}
	if err := f.Err(); err != nil {
		return nil, err
	}
	if unitErr != nil {
		return nil, unitErr
	}
	return q, nil
}

type fieldProblem struct{ msg string }

func (e *fieldProblem) Error() string { return e.msg }

// parseFilterQuantity parses one number filter value against template t.
func parseFilterQuantity(key, s string, t TemplateInfo) (*Quantity, error) {
	val, _, unit, err := units.ParseQuantity(s)
	if err != nil {
		if errors.Is(err, units.ErrInvalidNumber) {
			return nil, &fieldProblem{"not a number with an optional unit"}
		}
		return nil, domain.MapUnitsError(err)
	}
	switch {
	case t.Unit != "" && unit == "":
		return nil, &fieldProblem{"a unit of the same category as " + t.Unit + " is required"}
	case t.Unit == "" && unit != "":
		return nil, &fieldProblem{"this parameter has no unit; the value must not carry one"}
	case t.Unit != "" && !units.Compatible(t.Unit, unit):
		return nil, apierr.IncompatibleUnit(fmt.Sprintf("%s: unit %s is not of the same category as %s", key, unit, t.Unit))
	}
	return &Quantity{Val: val, Unit: unit}, nil
}

// NeedsEffective reports whether answering the query needs the effective
// parameters of every candidate (param filters, param sort, missingParameters
// filter). Otherwise only the returned page needs them.
func (q *Query) NeedsEffective() bool {
	return q.filtersEffective() || q.Sorter.kind == sortParam
}

// filtersEffective reports whether a filter is on effective parameters.
func (q *Query) filtersEffective() bool {
	return len(q.Filters) > 0 || q.MissingParameters != nil
}

// Candidate is a part with its computed parameters, input of match and Select.
type Candidate struct {
	Part    *Part
	Eff     []EffectiveParameter
	Missing []MissingParameter
	Images  []EffectiveImage
	Links   []EffectiveLink
}

// read returns the read model of the part.
func (c Candidate) read() PartRead {
	return PartRead{PartView: c.Part.View(), EffectiveParameters: c.Eff, MissingParameters: c.Missing, EffectiveImages: c.Images, EffectiveLinks: c.Links}
}

func effOf(c Candidate, id bson.ObjectID) (EffectiveParameter, bool) {
	h := id.Hex()
	for _, e := range c.Eff {
		if e.TemplateID == h {
			return e, true
		}
	}
	return EffectiveParameter{}, false
}

// matches reports whether the effective value e satisfies the filter. Stored
// values that cannot be compared never match.
func (fl *Filter) matches(e EffectiveParameter) bool {
	if fl.Type != domain.TypeNumber {
		return fl.Str != nil && e.Value == *fl.Str
	}
	val, err := units.ParseNumber(e.Value)
	if err != nil {
		return false
	}
	unit := ""
	if e.Unit != nil {
		unit = *e.Unit
	}
	cmp := func(b *Quantity) (int, bool) {
		c, err := units.Compare(val, unit, b.Val, b.Unit)
		return c, err == nil
	}
	if fl.Eq != nil {
		if c, ok := cmp(fl.Eq); !ok || c != 0 {
			return false
		}
	}
	if fl.Min != nil {
		if c, ok := cmp(fl.Min); !ok || c < 0 {
			return false
		}
	}
	if fl.Max != nil {
		if c, ok := cmp(fl.Max); !ok || c > 0 {
			return false
		}
	}
	return true
}

// match reports whether c satisfies the param and missingParameters filters.
// c must carry its effective parameters when q.NeedsEffective().
func (q *Query) match(c Candidate) bool {
	if q.MissingParameters != nil && (len(c.Missing) > 0) != *q.MissingParameters {
		return false
	}
	for i := range q.Filters {
		e, ok := effOf(c, q.Filters[i].Template)
		if !ok || !q.Filters[i].matches(e) {
			return false
		}
	}
	return true
}

// matchRow reports whether c, which the database filter kept, is a row: it
// matches itself or, in a grouped list, one of its variants does.
func (q *Query) matchRow(c Candidate) bool {
	return q.matchingVariants[c.Part.ID] > 0 || q.match(c)
}

// cursor is the content of an opaque page cursor: the sort it belongs to and
// the key of the last item of the previous page. Key is the name, the
// updatedAt time in Unix milliseconds or the parameter value. Level is set by
// the relevance sort only, where Key is the name.
type cursor struct {
	Sort    string `json:"s"`
	Level   *int   `json:"l,omitempty"`
	Missing bool   `json:"m,omitempty"`
	Key     string `json:"k"`
	ID      string `json:"id"`
}

func badCursor() error {
	return apierr.InvalidRequest("invalid cursor", apierr.FieldError{Field: "cursor", Code: "invalid", Message: "malformed cursor"})
}

// decodeCursor decodes raw and checks that it belongs to this sort and names a
// well-formed id.
func (s Sorter) decodeCursor(raw string) (cursor, bson.ObjectID, error) {
	var c cursor
	if err := pagination.DecodeCursor(raw, &c); err != nil {
		return cursor{}, bson.NilObjectID, err
	}
	id, err := bson.ObjectIDFromHex(c.ID)
	if err != nil || c.Sort != s.raw {
		return cursor{}, bson.NilObjectID, badCursor()
	}
	return c, id, nil
}

// level is how well a part with this search text matches q: 0 its name is the
// whole q, 1 its name starts with it, 2 its name contains every word, 3 only
// other fields do. All compared normalized; the name is the first line of the
// text. levelStage computes the same in MongoDB.
func (s Sorter) level(text string) int {
	name, _, _ := strings.Cut(text, "\n")
	switch {
	case name == s.phrase:
		return 0
	case strings.HasPrefix(name, s.phrase):
		return 1
	case !slices.ContainsFunc(s.words, func(w string) bool { return !strings.Contains(name, w) }):
		return 2
	}
	return maxLevel
}

// levelStage is the aggregation stage that adds level to every part, in
// levelField. It compares bytes, so the collation does not come into it.
func (s Sorter) levelStage() bson.D {
	op := func(name string, args ...any) bson.D { return bson.D{{Key: name, Value: bson.A(args)}} }
	// $literal, as a word may start with "$".
	at := func(sub string) bson.D {
		return op("$indexOfBytes", "$$name", bson.D{{Key: "$literal", Value: sub}})
	}
	starts := op("$eq", at(s.phrase), 0)
	contains := bson.A{}
	for _, w := range s.words {
		contains = append(contains, op("$gte", at(w), 0))
	}
	branch := func(level int, when bson.D) bson.D {
		return bson.D{{Key: "case", Value: when}, {Key: "then", Value: level}}
	}
	name := op("$arrayElemAt", op("$split", op("$ifNull", "$searchText", ""), "\n"), 0)
	return bson.D{{Key: "$addFields", Value: bson.D{{Key: levelField, Value: bson.D{{Key: "$let", Value: bson.D{
		{Key: "vars", Value: bson.D{{Key: "name", Value: name}}},
		{Key: "in", Value: bson.D{{Key: "$switch", Value: bson.D{
			{Key: "branches", Value: bson.A{
				branch(0, op("$and", starts, op("$eq", bson.D{{Key: "$strLenBytes", Value: "$$name"}}, len(s.phrase)))),
				branch(1, starts),
				branch(2, bson.D{{Key: "$and", Value: contains}}),
			}},
			{Key: "default", Value: maxLevel},
		}}}},
	}}}}}}}
}

// order is the MongoDB sort document of the relevance, name and -updatedAt
// sorts; the first two also need store.CICollation.
func (s Sorter) order() bson.D {
	switch s.kind {
	case sortUpdated:
		return bson.D{{Key: "updatedAt", Value: -1}, {Key: "_id", Value: 1}}
	case sortRelevance:
		return bson.D{{Key: levelField, Value: 1}, {Key: "name", Value: 1}, {Key: "_id", Value: 1}}
	}
	return bson.D{{Key: "name", Value: 1}, {Key: "_id", Value: 1}}
}

// after is the condition selecting what follows cur in order(). The bound next
// to the $or is implied by it and lets an index start at the cursor.
func (s Sorter) after(cur string) (bson.D, error) {
	c, id, err := s.decodeCursor(cur)
	if err != nil {
		return nil, err
	}
	if c.Missing || (c.Level != nil) != (s.kind == sortRelevance) {
		return nil, badCursor()
	}
	field, from, past := "name", "$gte", "$gt"
	var key any = c.Key
	if s.kind == sortUpdated {
		ms, err := strconv.ParseInt(c.Key, 10, 64)
		if err != nil {
			return nil, badCursor()
		}
		field, from, past, key = "updatedAt", "$lte", "$lt", bson.DateTime(ms)
	}
	cond := bson.D{
		{Key: field, Value: bson.D{{Key: from, Value: key}}},
		{Key: "$or", Value: bson.A{
			bson.D{{Key: field, Value: bson.D{{Key: past, Value: key}}}},
			bson.D{{Key: "_id", Value: bson.D{{Key: "$gt", Value: id}}}},
		}},
	}
	if s.kind != sortRelevance {
		return cond, nil
	}
	if *c.Level < 0 || *c.Level > maxLevel {
		return nil, badCursor()
	}
	return bson.D{{Key: "$or", Value: bson.A{
		bson.D{{Key: levelField, Value: bson.D{{Key: "$gt", Value: *c.Level}}}},
		append(bson.D{{Key: levelField, Value: *c.Level}}, cond...),
	}}}, nil
}

// cursorAt is the cursor of the page following p in order().
func (s Sorter) cursorAt(p *Part) (string, error) {
	c := cursor{Sort: s.raw, Key: p.Name, ID: p.ID.Hex()}
	switch s.kind {
	case sortUpdated:
		c.Key = strconv.FormatInt(p.UpdatedAt.UnixMilli(), 10)
	case sortRelevance:
		level := s.level(p.SearchText)
		c.Level = &level
	}
	return pagination.EncodeCursor(c)
}

// sortKey is the position of an item in the order of a param sort: the value
// (missing sorts last) and the id as tie-breaker.
type sortKey struct {
	missing bool
	num     *big.Rat
	str     string
	id      string
}

// keyOf computes the param sort key of c from the effective value: numbers by
// their exact value converted to the base unit, everything else by its string.
func (s Sorter) keyOf(c Candidate) sortKey {
	k := sortKey{id: c.Part.ID.Hex()}
	e, ok := effOf(c, s.template)
	if !ok {
		k.missing = true
		return k
	}
	if !s.numeric() {
		k.str = e.Value
		return k
	}
	v, err := units.ParseNumber(e.Value)
	if err == nil && e.Unit != nil {
		v, err = units.ToBase(v, *e.Unit)
	}
	if err != nil {
		k.missing = true
		return k
	}
	k.num = v
	return k
}

// compare orders two keys: values, values that are missing last, then id.
func (s Sorter) compare(a, b sortKey) int {
	if a.missing != b.missing {
		if a.missing {
			return 1
		}
		return -1
	}
	if !a.missing {
		var c int
		if s.numeric() {
			c = a.num.Cmp(b.num)
		} else {
			c = strings.Compare(a.str, b.str)
		}
		if c != 0 {
			return c
		}
	}
	return strings.Compare(a.id, b.id)
}

// maxNumericKeyLen is well above the longest numeric key: a value has at most
// units.MaxNumberLen (64) characters and a unit factor under 20 digits, so
// numerator and denominator of the converted value stay under 90 digits each.
const maxNumericKeyLen = 256

// numericKeyRE is the form of (*big.Rat).RatString.
var numericKeyRE = regexp.MustCompile(`^-?\d+(/[1-9]\d*)?$`)

func (s Sorter) encode(k sortKey) (string, error) {
	c := cursor{Sort: s.raw, Missing: k.missing, ID: k.id, Key: k.str}
	if k.num != nil {
		c.Key = k.num.RatString()
	}
	return pagination.EncodeCursor(c)
}

func (s Sorter) decode(raw string) (sortKey, error) {
	c, _, err := s.decodeCursor(raw)
	if err != nil {
		return sortKey{}, err
	}
	k := sortKey{missing: c.Missing, id: c.ID, str: c.Key}
	if s.numeric() && !c.Missing {
		// SetString also takes exponents and other bases, where a short text
		// makes a huge number, so only the form of RatString gets to it.
		if len(c.Key) > maxNumericKeyLen || !numericKeyRE.MatchString(c.Key) {
			return sortKey{}, badCursor()
		}
		r, ok := new(big.Rat).SetString(c.Key)
		if !ok {
			return sortKey{}, badCursor()
		}
		k.num = r
		k.str = ""
	}
	return k, nil
}

// Select answers a param sort, which MongoDB cannot do (values compare by
// exact unit conversion): it applies the filters to cands, sorts them and
// returns the page after cursor (empty for the first page) with at most limit
// items, plus the cursor of the next page (nil at the end). Paging is keyset
// based: the cursor holds the sort key and id of the last item, so it stays
// valid when other parts are added or changed between requests. cands must
// carry their effective parameters.
func (q *Query) Select(cands []Candidate, limit int, cur string) ([]Candidate, *string, error) {
	var after *sortKey
	if cur != "" {
		k, err := q.Sorter.decode(cur)
		if err != nil {
			return nil, nil, err
		}
		after = &k
	}
	type keyed struct {
		c Candidate
		k sortKey
	}
	var items []keyed
	for _, c := range cands {
		if q.matchRow(c) {
			items = append(items, keyed{c, q.Sorter.keyOf(c)})
		}
	}
	sort.Slice(items, func(i, j int) bool { return q.Sorter.compare(items[i].k, items[j].k) < 0 })
	start := 0
	if after != nil {
		start = sort.Search(len(items), func(i int) bool { return q.Sorter.compare(items[i].k, *after) > 0 })
	}
	end := min(start+limit, len(items))
	page := make([]Candidate, 0, end-start)
	for _, it := range items[start:end] {
		page = append(page, it.c)
	}
	if end >= len(items) || end == start {
		return page, nil, nil
	}
	next, err := q.Sorter.encode(items[end-1].k)
	if err != nil {
		return nil, nil, err
	}
	return page, &next, nil
}
