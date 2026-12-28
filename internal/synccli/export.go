package synccli

// export reads what partbook manages through the public API and writes it as
// files of the source. The result is closed: everything a written record
// refers to is written too, has a file already, or is the source's.

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/team6083/partbook/internal/catalog"
	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/imports"
	"github.com/team6083/partbook/internal/parts"
	"github.com/team6083/partbook/internal/sourcing"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/syncrepo"
)

// catalogue is everything on the server, by id.
type catalogue struct {
	categories map[string]catalog.CategoryView
	templates  map[string]catalog.TemplateView
	companies  map[string]sourcing.CompanyView
	parts      map[string]parts.PartView
	mps        map[string]sourcing.ManufacturerPartView
	sps        map[string]sourcing.SupplierPartView
}

// fetchAll reads every page of the list at endpoint.
func fetchAll[T any](c *cli, cl *client, endpoint string, id func(T) string) (map[string]T, error) {
	out := map[string]T{}
	cursor := ""
	for {
		q := url.Values{"limit": {"200"}, "status": {"all"}} // lists without a status ignore it
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var page struct {
			Items      []T     `json:"items"`
			NextCursor *string `json:"nextCursor"`
		}
		if err := cl.call(c.ctx, requestTimeout, http.MethodGet, endpoint+"?"+q.Encode(), nil, nil, &page); err != nil {
			return nil, err
		}
		if page.Items == nil {
			return nil, fmt.Errorf("unexpected answer of %s: no items", endpoint)
		}
		for _, item := range page.Items {
			out[id(item)] = item
		}
		if page.NextCursor == nil {
			return out, nil
		}
		if *page.NextCursor == cursor {
			return nil, fmt.Errorf("the pages of %s do not end", endpoint)
		}
		cursor = *page.NextCursor
	}
}

func fetchCatalogue(c *cli, cl *client) (cat catalogue, err error) {
	if cat.categories, err = fetchAll(c, cl, "/categories", func(v catalog.CategoryView) string { return v.ID }); err != nil {
		return cat, err
	}
	if cat.templates, err = fetchAll(c, cl, "/parameter-templates", func(v catalog.TemplateView) string { return v.ID }); err != nil {
		return cat, err
	}
	if cat.companies, err = fetchAll(c, cl, "/companies", func(v sourcing.CompanyView) string { return v.ID }); err != nil {
		return cat, err
	}
	if cat.parts, err = fetchAll(c, cl, "/parts", func(v parts.PartView) string { return v.ID }); err != nil {
		return cat, err
	}
	if cat.mps, err = fetchAll(c, cl, "/manufacturer-parts",
		func(v sourcing.ManufacturerPartView) string { return v.ID }); err != nil {
		return cat, err
	}
	cat.sps, err = fetchAll(c, cl, "/supplier-parts", func(v sourcing.SupplierPartView) string { return v.ID })
	return cat, err
}

// sorted is the values of m by id, so that the same data gives the same files.
func sorted[T any](m map[string]T) []T {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	out := make([]T, len(ids))
	for i, id := range ids {
		out[i] = m[id]
	}
	return out
}

// filed is what the files of the directory adopt already.
type filed struct {
	keys  map[string]string // object id: key
	parts map[string]string // part id: path of its file
}

func filedObjects(repo *syncrepo.Repo) filed {
	f := filed{keys: map[string]string{}, parts: map[string]string{}}
	add := func(a *external.Adopt, key string) {
		if a != nil {
			f.keys[a.ID] = key
		}
	}
	for _, c := range repo.State.Categories {
		add(c.Adopt, c.Key)
	}
	for _, t := range repo.State.ParameterTemplates {
		add(t.Adopt, t.Key)
	}
	for _, c := range repo.State.Companies {
		add(c.Adopt, c.Key)
	}
	for _, p := range repo.State.Parts {
		add(p.Adopt, p.Key)
		if p.Adopt != nil {
			f.parts[p.Adopt.ID] = p.Path
		}
		for _, m := range p.ManufacturerParts {
			add(m.Adopt, m.Key)
		}
		for _, s := range p.SupplierParts {
			add(s.Adopt, s.Key)
		}
	}
	return f
}

// selection is what export writes and why it may not.
type selection struct {
	source string
	cat    catalogue
	filed  filed
	// adopt is whether records and notes name the objects to take over.
	adopt bool
	// The objects to write, by id.
	categories, templates, companies, parts, mps, sps map[string]bool

	problems []string
	notes    []string
	inactive map[string]int // kind
}

// refer checks the reference of from to the object named what, and reports
// whether that object has to be written too.
func (s *selection) refer(from, what string, by *store.ManagedBy) bool {
	switch {
	case by == nil:
		return true
	case by.Source == s.source:
		return false // already a file; its key is used
	}
	s.problems = append(s.problems, fmt.Sprintf("%s refers to %s, which the source %s manages", from, what, by.Source))
	return false
}

func (s *selection) missing(from, id string) {
	s.problems = append(s.problems, fmt.Sprintf("%s refers to %s, which the server did not list; run the export again", from, id))
}

func (s *selection) category(from, id string) {
	c, ok := s.cat.categories[id]
	if !ok {
		s.missing(from, id)
		return
	}
	name := fmt.Sprintf("category %q (%s)", c.Name, c.ID)
	if !s.refer(from, name, c.ManagedBy) || s.categories[id] {
		return
	}
	s.categories[id] = true
	if c.ParentID != nil {
		s.category(name, *c.ParentID)
	}
}

func (s *selection) template(from, id string) {
	t, ok := s.cat.templates[id]
	if !ok {
		s.missing(from, id)
		return
	}
	if s.refer(from, fmt.Sprintf("parameter template %q (%s)", t.Name, t.ID), t.ManagedBy) {
		s.templates[id] = true
	}
}

func (s *selection) company(from, id string) {
	c, ok := s.cat.companies[id]
	if !ok {
		s.missing(from, id)
		return
	}
	if s.refer(from, fmt.Sprintf("company %q (%s)", c.Name, c.ID), c.ManagedBy) {
		s.companies[id] = true
	}
}

func partName(p parts.PartView) string { return fmt.Sprintf("part %q (%s)", p.Name, p.ID) }

// part selects an active partbook part and what it refers to.
func (s *selection) part(id string) {
	if s.parts[id] {
		return
	}
	s.parts[id] = true
	p := s.cat.parts[id]
	name := partName(p)
	s.category(name, p.CategoryID)
	for _, v := range p.Parameters {
		s.template(name, v.TemplateID)
	}
	for _, id := range p.VariantParameters {
		s.template(name, id)
	}
	if p.VariantOfID == nil {
		return
	}
	t, ok := s.cat.parts[*p.VariantOfID]
	switch {
	case !ok:
		s.missing(name, *p.VariantOfID)
	case t.Status != store.StatusActive:
		s.problems = append(s.problems, fmt.Sprintf("%s is a variant of the inactive %s", name, partName(t)))
	case s.refer(name, partName(t), t.ManagedBy):
		s.part(t.ID)
	}
}

// sourced selects a manufacturer or supplier part named name, the object m of
// the part partID, when it can be written. All part numbers of the parts that
// are written, or in scope, are looked at.
func (s *selection) sourced(kind, name, partID, status string, m store.MetaView) bool {
	if m.ManagedBy != nil {
		return false
	}
	if _, ok := s.filed.keys[m.ID]; ok {
		return true // selected for what it refers to, then left out
	}
	p, ok := s.cat.parts[partID]
	path, hasFile := s.filed.parts[partID]
	if ok && p.ManagedBy != nil && p.ManagedBy.Source == s.source {
		path, hasFile = p.ManagedBy.Path, true
	}
	switch {
	case !ok:
		s.missing(name, partID)
	case p.ManagedBy != nil && p.ManagedBy.Source != s.source:
		if status != store.StatusActive {
			s.inactive[kind]++
		} else {
			s.notes = append(s.notes, fmt.Sprintf("not written: %s belongs to %s of the source %s", name, partName(p), p.ManagedBy.Source))
		}
	case hasFile:
		if status != store.StatusActive {
			s.inactive[kind]++
			break
		}
		note := fmt.Sprintf("not written: %s belongs to %s, whose file exists already (%s); add it there", name, partName(p), path)
		if s.adopt {
			note += fmt.Sprintf(" with adopt: {id: %q, version: %d}", m.ID, m.Version)
		}
		s.notes = append(s.notes, note)
	case status != store.StatusActive || p.Status != store.StatusActive:
		// Deactivating a part leaves its part numbers active; they go with it.
		s.inactive[kind]++
	default:
		return true
	}
	return false
}

// subtree reports whether the category id is one of roots or below one.
func (s *selection) subtree(id string, roots []string) bool {
	c := s.cat.categories[id]
	return slices.ContainsFunc(roots, func(root string) bool { return root == id || slices.Contains(c.AncestorIDs, root) })
}

// selectObjects decides what is written: everything partbook manages, or with
// roots the parts below those categories and what they need.
func selectObjects(source string, cat catalogue, roots []string, in filed, adopt bool) *selection {
	s := &selection{
		source: source, cat: cat, filed: in, adopt: adopt, inactive: map[string]int{},
		categories: map[string]bool{}, templates: map[string]bool{}, companies: map[string]bool{},
		parts: map[string]bool{}, mps: map[string]bool{}, sps: map[string]bool{},
	}
	everything := len(roots) == 0
	if everything {
		for _, c := range sorted(cat.categories) {
			if c.ManagedBy == nil {
				s.category("", c.ID)
			}
		}
		for _, t := range sorted(cat.templates) {
			if t.ManagedBy == nil {
				s.templates[t.ID] = true
			}
		}
		for _, c := range sorted(cat.companies) {
			if c.ManagedBy == nil {
				s.companies[c.ID] = true
			}
		}
	}
	inScope := func(partID string) bool {
		p, ok := cat.parts[partID]
		return everything || ok && s.subtree(p.CategoryID, roots)
	}
	for _, p := range sorted(cat.parts) {
		if p.ManagedBy != nil || !inScope(p.ID) {
			continue
		}
		if p.Status != store.StatusActive {
			s.inactive[imports.KindParts]++
			continue
		}
		s.part(p.ID)
	}

	for _, m := range sorted(cat.mps) {
		name := fmt.Sprintf("manufacturer part %q (%s)", m.MPN, m.ID)
		if (s.parts[m.PartID] || inScope(m.PartID)) && s.sourced(imports.KindMPs, name, m.PartID, m.Status, m.MetaView) {
			s.mps[m.ID] = true
			s.company(name, m.CompanyID)
		}
	}
	for _, p := range sorted(cat.sps) {
		name := fmt.Sprintf("supplier part %s (%s)", supplierLabel(p), p.ID)
		if !s.parts[p.PartID] && !inScope(p.PartID) || !s.sourced(imports.KindSPs, name, p.PartID, p.Status, p.MetaView) {
			continue
		}
		s.sps[p.ID] = true
		s.company(name, p.CompanyID)
		if p.ManufacturerPartID == nil {
			continue
		}
		m, ok := cat.mps[*p.ManufacturerPartID]
		switch {
		case !ok:
			s.missing(name, *p.ManufacturerPartID)
		case m.Status != store.StatusActive:
			s.problems = append(s.problems, fmt.Sprintf("%s refers to the inactive manufacturer part %q (%s)", name, m.MPN, m.ID))
		default:
			s.refer(name, "manufacturer part "+m.MPN, m.ManagedBy)
		}
	}

	// The templates the categories bind are added by the caller, which reads
	// the bindings.
	return s
}

func supplierLabel(p sourcing.SupplierPartView) string {
	if p.SKU != nil {
		return fmt.Sprintf("%q", *p.SKU)
	}
	return "without sku"
}

// dropFiled removes what has a file already from the objects to write. They
// were selected like the others, so that a file that was deleted comes back
// when another one refers to its object.
func (s *selection) dropFiled() {
	for _, ids := range []map[string]bool{s.categories, s.templates, s.companies, s.parts, s.mps, s.sps} {
		for id := range ids {
			if _, ok := s.filed.keys[id]; ok {
				delete(ids, id)
			}
		}
	}
}

// file is one record to write.
type file struct {
	path   string
	record any
}

// records builds the files of the selection. bindings are the own bindings of
// the selected categories, taken the keys that may not be used.
func (s *selection) records(bindings map[string][]catalog.EffectiveParameterView, taken keySet) []file {
	keys := maps.Clone(s.filed.keys) // id: key
	// The source's own objects, inactive ones included, keep their keys.
	existing := func(id string, by *store.ManagedBy) {
		if by != nil && by.Source == s.source {
			keys[id], taken[by.Key] = by.Key, true
		}
	}
	for id, v := range s.cat.categories {
		existing(id, v.ManagedBy)
	}
	for id, v := range s.cat.templates {
		existing(id, v.ManagedBy)
	}
	for id, v := range s.cat.companies {
		existing(id, v.ManagedBy)
	}
	for id, v := range s.cat.parts {
		existing(id, v.ManagedBy)
	}
	for id, v := range s.cat.mps {
		existing(id, v.ManagedBy)
	}
	for id, v := range s.cat.sps {
		existing(id, v.ManagedBy)
	}

	name := func(ids map[string]bool, kind string, label func(id string) string) {
		for _, id := range sortedIDs(ids) {
			keys[id] = taken.take(slug(label(id)), kind+"-"+id)
		}
	}
	name(s.categories, "category", func(id string) string { return s.cat.categories[id].Name })
	name(s.templates, "template", func(id string) string { return s.cat.templates[id].Name })
	name(s.companies, "company", func(id string) string { return s.cat.companies[id].Name })
	name(s.parts, "part", func(id string) string { return s.cat.parts[id].Name })
	numbered := func(partID, number string) string {
		if n := slug(number); n != "" {
			return slug(keys[partID] + "-" + n)
		}
		return ""
	}
	name(s.mps, "manufacturer-part", func(id string) string {
		m := s.cat.mps[id]
		return numbered(m.PartID, m.MPN)
	})
	name(s.sps, "supplier-part", func(id string) string {
		p := s.cat.sps[id]
		if p.SKU == nil {
			return ""
		}
		return numbered(p.PartID, *p.SKU)
	})

	// filePath folders a file by the keys of a category and its ancestors.
	filePath := func(folder, categoryID, key string) string {
		var chain []string
		if c, ok := s.cat.categories[categoryID]; ok {
			for _, id := range append(slices.Clone(c.AncestorIDs), c.ID) {
				chain = append(chain, keys[id])
			}
		}
		for {
			p := path.Join(append(append([]string{folder}, chain...), key+".yaml")...)
			if utf8.RuneCountInString(p) <= external.MaxPathLen || len(chain) == 0 {
				return p
			}
			chain = chain[:len(chain)-1] // too deep for a path of a record
		}
	}
	ref := func(id *string) *string {
		if id == nil {
			return nil
		}
		k := keys[*id]
		return &k
	}
	// A field that has its default is left out.
	unless := func(value, def bool) *bool {
		if value == def {
			return nil
		}
		return &value
	}

	adopt := func(m store.MetaView) *external.Adopt {
		if !s.adopt {
			return nil
		}
		return &external.Adopt{ID: m.ID, Version: m.Version}
	}

	var files []file
	for _, id := range sortedIDs(s.categories) {
		c := s.cat.categories[id]
		r := external.Category{Key: keys[id], Adopt: adopt(c.MetaView), Name: c.Name, Description: c.Description, Parent: ref(c.ParentID)}
		for _, b := range bindings[id] {
			required := b.Required
			r.Parameters = append(r.Parameters, external.CategoryParameter{Template: keys[b.TemplateID], Required: &required})
		}
		slices.SortFunc(r.Parameters, func(a, b external.CategoryParameter) int { return cmp.Compare(a.Template, b.Template) })
		parent := ""
		if c.ParentID != nil {
			parent = *c.ParentID
		}
		files = append(files, file{filePath(syncrepo.Categories, parent, r.Key), r})
	}
	for _, id := range sortedIDs(s.templates) {
		t := s.cat.templates[id]
		r := external.ParameterTemplate{
			Key: keys[id], Adopt: adopt(t.MetaView), Name: t.Name, Description: t.Description, Type: t.Type, Unit: t.Unit, Choices: nilIfEmpty(t.Choices),
		}
		files = append(files, file{path.Join(syncrepo.Templates, r.Key+".yaml"), r})
	}
	for _, id := range sortedIDs(s.companies) {
		c := s.cat.companies[id]
		r := external.Company{
			Key: keys[id], Adopt: adopt(c.MetaView), Name: c.Name, Website: c.Website, Description: c.Description,
			IsManufacturer: c.IsManufacturer, IsSupplier: c.IsSupplier,
			Aliases: nilIfEmpty(c.Aliases), DefaultCurrency: c.DefaultCurrency,
		}
		files = append(files, file{path.Join(syncrepo.Companies, r.Key+".yaml"), r})
	}
	nested := map[string]*external.Part{}
	for _, id := range sortedIDs(s.parts) {
		p := s.cat.parts[id]
		r := &external.Part{
			Key: keys[id], Adopt: adopt(p.MetaView), Name: p.Name, Description: p.Description, Category: keys[p.CategoryID], Unit: p.Unit,
			VariantOf:  ref(p.VariantOfID),
			IsTemplate: unless(p.IsTemplate, parts.DefaultIsTemplate), IsVirtual: unless(p.IsVirtual, parts.DefaultIsVirtual),
			IsPurchaseable: unless(p.IsPurchaseable, parts.DefaultIsPurchaseable),
			IsAssembly:     unless(p.IsAssembly, parts.DefaultIsAssembly),
		}
		if p.TrackingMode != parts.DefaultTrackingMode {
			r.TrackingMode = &p.TrackingMode
		}
		for _, id := range p.VariantParameters {
			r.VariantParameters = append(r.VariantParameters, keys[id])
		}
		for _, im := range p.Images {
			r.Images = append(r.Images, external.Image{URL: im.URL, Alt: im.Alt})
		}
		for _, v := range p.Parameters {
			r.Parameters = append(r.Parameters, external.ParameterValue{Template: keys[v.TemplateID], Value: v.Value, Unit: v.Unit})
		}
		slices.SortFunc(r.Parameters, func(a, b external.ParameterValue) int { return cmp.Compare(a.Template, b.Template) })
		nested[id] = r
	}
	for _, id := range sortedIDs(s.mps) {
		m := s.cat.mps[id]
		p := nested[m.PartID]
		p.ManufacturerParts = append(p.ManufacturerParts, external.ManufacturerPart{
			Key: keys[id], Adopt: adopt(m.MetaView), Company: keys[m.CompanyID], MPN: m.MPN, URL: m.URL, Description: m.Description,
		})
	}
	for _, id := range sortedIDs(s.sps) {
		v := s.cat.sps[id]
		r := external.SupplierPart{
			Key: keys[id], Adopt: adopt(v.MetaView), Company: keys[v.CompanyID], ManufacturerPart: ref(v.ManufacturerPartID),
			SKU: v.SKU, URL: v.URL, GTIN: v.GTIN, PackUnit: v.PackUnit, Description: v.Description,
		}
		if v.PackQuantity != sourcing.DefaultPackQuantity {
			r.PackQuantity = &v.PackQuantity
		}
		p := nested[v.PartID]
		p.SupplierParts = append(p.SupplierParts, r)
	}
	for _, id := range sortedIDs(s.parts) {
		files = append(files, file{filePath(syncrepo.Parts, s.cat.parts[id].CategoryID, keys[id]), *nested[id]})
	}
	return files
}

func sortedIDs(m map[string]bool) []string {
	ids := make([]string, 0, len(m))
	for id := range m {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func nilIfEmpty(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// reservedKeys are the keys and file names that the directory uses already.
func reservedKeys(repo *syncrepo.Repo) keySet {
	taken := keySet{}
	for _, c := range repo.State.Categories {
		taken[c.Key] = true
	}
	for _, t := range repo.State.ParameterTemplates {
		taken[t.Key] = true
	}
	for _, c := range repo.State.Companies {
		taken[c.Key] = true
	}
	for _, p := range repo.State.Parts {
		taken[p.Key] = true
		for _, m := range p.ManufacturerParts {
			taken[m.Key] = true
		}
		for _, s := range p.SupplierParts {
			taken[s.Key] = true
		}
	}
	for _, f := range repo.Files {
		taken[strings.ToLower(strings.TrimSuffix(path.Base(f), ".yaml"))] = true
	}
	return taken
}

// writeFiles writes every file or, when one fails, none of them. An existing
// file is never overwritten.
func writeFiles(dir string, files []file) error {
	data := make([][]byte, len(files))
	for i, f := range files {
		var err error
		if data[i], err = syncrepo.Marshal(f.record); err != nil {
			return err
		}
		// Keys come from the server: none may lead out of the directory.
		if !filepath.IsLocal(filepath.FromSlash(f.path)) {
			return fmt.Errorf("%q is not a path inside the directory", f.path)
		}
		if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(f.path))); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s exists already", f.path)
		}
	}
	var written []string
	write := func(name string, content []byte) error {
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return err
		}
		out, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		written = append(written, name)
		_, err = out.Write(content)
		return errors.Join(err, out.Close())
	}
	for i, f := range files {
		if err := write(filepath.Join(dir, filepath.FromSlash(f.path)), data[i]); err != nil {
			for _, name := range written {
				_ = os.Remove(name)
			}
			return err
		}
	}
	return nil
}

const (
	takeoverNote = "Note: the next apply of these files takes the objects over for good: from then on\n" +
		"they are changed only in the files, and there is no way back. Preview first.\n"
	noAdoptNote = "Note: without adopt these files are for a server that does not have this data;\n" +
		"applying them where they came from fails with \"duplicate\" errors.\n" +
		"Links of parts are not written: the other server will not have them.\n"
)

func (c *cli) export() int {
	repo, ok := c.load()
	if !ok {
		return exitFailed
	}
	if len(repo.Problems) > 0 {
		printProblems(c.stderr, repo.Problems)
		printf(c.stderr, "fix these before exporting; nothing was written\n")
		return exitData
	}
	cl, err := newClient(c.getenv, c.redactor)
	if err != nil {
		return c.fail(err)
	}
	cat, err := fetchCatalogue(c, cl)
	if err != nil {
		return c.fail(err)
	}
	for _, id := range c.categories {
		if _, ok := cat.categories[id]; !ok {
			printf(c.stderr, "partbook-sync export: the server has no category %q\n", id)
			return exitFailed
		}
	}

	sel := selectObjects(repo.Source, cat, c.categories, filedObjects(repo), !c.noAdopt)
	bindings := map[string][]catalog.EffectiveParameterView{}
	for _, id := range sortedIDs(sel.categories) {
		var view catalog.BindingsView
		err := cl.call(c.ctx, requestTimeout, http.MethodGet, "/categories/"+url.PathEscape(id)+"/parameters", nil, nil, &view)
		if err != nil {
			return c.fail(err)
		}
		for _, b := range view.Items {
			if b.Own {
				sel.template("category "+cat.categories[id].Name, b.TemplateID)
				bindings[id] = append(bindings[id], b)
			}
		}
	}

	for _, n := range sel.notes {
		printf(c.stdout, "%s\n", clean(n))
	}
	if n := sel.inactive; len(n) > 0 {
		printf(c.stdout, "left out as inactive or of an inactive part: %d parts, %d manufacturer parts, %d supplier parts\n",
			n[imports.KindParts], n[imports.KindMPs], n[imports.KindSPs])
	}
	if len(sel.problems) > 0 {
		slices.Sort(sel.problems)
		for _, p := range slices.Compact(sel.problems) {
			printf(c.stderr, "%s\n", clean(p))
		}
		printf(c.stderr, "nothing was written\n")
		return exitData
	}
	sel.dropFiled()
	files := sel.records(bindings, reservedKeys(repo))
	if err := writeFiles(c.dir, files); err != nil {
		printf(c.stderr, "partbook-sync export: %s; nothing was written\n", clean(err.Error()))
		return exitFailed
	}
	printf(c.stdout, "wrote %d files: %d categories, %d parameter templates, %d companies, %d parts "+
		"(with %d manufacturer parts and %d supplier parts)\n", len(files), len(sel.categories), len(sel.templates),
		len(sel.companies), len(sel.parts), len(sel.mps), len(sel.sps))
	switch {
	case len(files) == 0:
	case c.noAdopt:
		printf(c.stdout, "%s", noAdoptNote)
	default:
		printf(c.stdout, "%s", takeoverNote)
	}

	repo, ok = c.load()
	if !ok {
		return exitFailed
	}
	if problems := repo.Check(); len(problems) > 0 {
		printProblems(c.stderr, problems)
		printf(c.stderr, "the directory has %d problems\n", len(problems))
		return exitData
	}
	printf(c.stdout, "check: ok, %d records\n", repo.State.Count())
	return exitOK
}
