package synccli

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/syncrepo"
)

func (s *server) items(path string) []obj {
	s.t.Helper()
	var out []obj
	for _, v := range s.call("GET", path, nil, 0)["items"].([]any) {
		out = append(out, v.(obj))
	}
	return out
}

// snapshot is every active object with ids replaced by names, and without what
// differs between two copies of the same data.
func (s *server) snapshot() []string {
	s.t.Helper()
	categories := s.items("/categories")
	templates := s.items("/parameter-templates")
	companies := s.items("/companies?limit=200")
	partList := s.items("/parts?limit=200")
	mps := s.items("/manufacturer-parts?limit=200")
	sps := s.items("/supplier-parts?limit=200")

	labels := map[string]string{}
	byID := map[string]obj{}
	for _, c := range categories {
		byID[c["id"].(string)] = c
	}
	var categoryLabel func(c obj) string
	categoryLabel = func(c obj) string {
		if p, ok := c["parentId"].(string); ok {
			return categoryLabel(byID[p]) + "/" + c["name"].(string)
		}
		return "category:" + c["name"].(string)
	}
	for _, c := range categories {
		labels[c["id"].(string)] = categoryLabel(c)
	}
	for _, t := range templates {
		labels[t["id"].(string)] = "template:" + t["name"].(string)
	}
	for _, c := range companies {
		labels[c["id"].(string)] = "company:" + c["name"].(string)
	}
	for _, p := range partList {
		labels[p["id"].(string)] = "part:" + labels[p["categoryId"].(string)] + ":" + p["name"].(string)
	}
	for _, m := range mps {
		labels[m["id"].(string)] = "mp:" + labels[m["companyId"].(string)] + ":" + m["mpn"].(string)
	}
	for _, c := range categories {
		c["bindings"] = s.call("GET", "/categories/"+c["id"].(string)+"/parameters", nil, 0)["items"]
	}

	var relabel func(v any) any
	relabel = func(v any) any {
		switch v := v.(type) {
		case string:
			if l, ok := labels[v]; ok {
				return l
			}
		case []any:
			for i := range v {
				v[i] = relabel(v[i])
			}
			slices.SortFunc(v, func(a, b any) int { return strings.Compare(show(a), show(b)) })
		case obj:
			for k := range v {
				v[k] = relabel(v[k])
			}
		}
		return v
	}
	var out []string
	for _, o := range slices.Concat(categories, templates, companies, partList, mps, sps) {
		for _, k := range []string{"id", "version", "createdAt", "updatedAt", "createdBy", "updatedBy", "managedBy"} {
			delete(o, k)
		}
		raw, err := json.Marshal(relabel(o))
		if err != nil {
			s.t.Fatal(err)
		}
		out = append(out, string(raw))
	}
	slices.Sort(out)
	return out
}

type data struct {
	root, resistors, lower, shop, inactivePart, template, chinese, orphan string
}

// fill creates partbook data with what an export has to get right.
func fill(s *server) data {
	var d data
	d.root = s.create("/categories", obj{"name": "Electronics"})
	d.resistors = s.create("/categories", obj{"name": "電阻", "parentId": d.root, "description": "兩行\n  second line"})
	other := s.create("/categories", obj{"name": "Passives"})
	s.create("/categories", obj{"name": "Resistors", "parentId": d.root})
	d.lower = s.create("/categories", obj{"name": "resistors", "parentId": other})

	ohm := s.create("/parameter-templates", obj{"name": "阻值", "type": "number", "unit": "ohm"})
	pack := s.create("/parameter-templates", obj{"name": "Package", "type": "choice", "choices": []string{"0402", "0603", "no"}})
	note := s.create("/parameter-templates", obj{"name": "Note", "type": "text", "description": "free text"})
	rohs := s.create("/parameter-templates", obj{"name": "RoHS", "type": "boolean"})
	s.call("PUT", "/categories/"+d.root+"/parameters", obj{"parameters": []obj{
		{"templateId": pack, "required": false}, {"templateId": rohs, "required": true}}}, 1)
	s.call("PUT", "/categories/"+d.resistors+"/parameters", obj{"parameters": []obj{
		{"templateId": ohm, "required": true}, {"templateId": pack, "required": true}, {"templateId": note, "required": false}}}, 1)

	acme := s.create("/companies", obj{"name": "Acme", "isManufacturer": true, "aliases": []string{"ACME Corp", "艾克米"},
		"website": "https://acme.example.com", "description": "no", "defaultCurrency": "TWD"})
	maker := s.create("/companies", obj{"name": "Other Maker", "isManufacturer": true})
	d.shop = s.create("/companies", obj{"name": "商店", "isSupplier": true})

	d.template = s.create("/parts", obj{"name": "Resistor", "categoryId": d.resistors, "isTemplate": true,
		"variantParameters": []string{ohm, note, rohs}, "parameters": []obj{{"templateId": pack, "value": "0402"}}})
	variant := s.create("/parts", obj{"name": "Widget", "categoryId": d.resistors, "variantOfId": d.template, "unit": "m",
		"images":      []obj{{"url": "https://acme.example.com/w.png", "alt": "0805"}},
		"description": "0805", "trackingMode": "packaged", "isPurchaseable": false, "isAssembly": true, "isVirtual": true,
		"parameters": []obj{{"templateId": ohm, "value": "1 1/4", "unit": "kohm"}, {"templateId": note, "value": "1e3"},
			{"templateId": rohs, "value": "true"}}})
	s.create("/parts", obj{"name": "widget", "categoryId": d.resistors, "images": []obj{{"url": "https://acme.example.com/v.png"}}})
	d.chinese = s.create("/parts", obj{"name": "電容", "categoryId": d.lower})

	mp := s.create("/parts/"+variant+"/manufacturer-parts", obj{"companyId": acme, "mpn": "0805", "url": "https://acme.example.com/p",
		"description": "first"})
	s.create("/parts/"+variant+"/manufacturer-parts", obj{"companyId": maker, "mpn": "0805"})
	s.create("/parts/"+d.chinese+"/manufacturer-parts", obj{"companyId": acme, "mpn": "型號"})
	s.create("/parts/"+variant+"/supplier-parts", obj{"companyId": d.shop, "manufacturerPartId": mp, "sku": "2026-01-02", "gtin": "012345678905",
		"packQuantity": "10.0", "packUnit": "mm", "description": "reel"})
	s.create("/parts/"+variant+"/supplier-parts", obj{"companyId": d.shop, "url": "https://shop.example.com/x"})

	// Inactive objects cannot be expressed in a state.
	d.inactivePart = s.create("/parts", obj{"name": "Old", "categoryId": d.root})
	// Its supplier part stays active and is left out with it.
	d.orphan = s.create("/parts/"+d.inactivePart+"/supplier-parts", obj{"companyId": d.shop, "sku": "for-old"})
	s.call("POST", "/parts/"+d.inactivePart+"/deactivate", nil, 1)
	old := s.create("/parts/"+variant+"/manufacturer-parts", obj{"companyId": acme, "mpn": "old"})
	s.call("POST", "/manufacturer-parts/"+old+"/deactivate", nil, 1)
	return d
}

// files are the record files of dir and their content.
func files(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Base(p) == syncrepo.MarkerFile {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = read(t, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func emptyDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	put(t, dir, syncrepo.MarkerFile, "formatVersion: 1\nsource: sample\n")
	return dir
}

func TestExportRoundTrip(t *testing.T) {
	from := newServer(t)
	d := fill(from)
	dir := emptyDir(t)
	r := run(from.env(), "export", "--dir", dir, "--no-adopt")
	expect(t, r, exitOK, "inactive part: 1 parts, 1 manufacturer parts, 1 supplier parts", `"duplicate" errors`, "Links of parts are not written", "check: ok")
	expect(t, run(nil, "check", "--dir", dir), exitOK)

	got := files(t, dir)
	wantFiles := []string{
		"categories/electronics.yaml",
		"categories/electronics/category-" + d.resistors + ".yaml",
		"parts/electronics/category-" + d.resistors + "/resistor.yaml",
		"parts/electronics/category-" + d.resistors + "/widget.yaml",
		"parts/electronics/category-" + d.resistors + "/widget-2.yaml",
		"companies/company-" + d.shop + ".yaml",
		"companies/acme.yaml",
	}
	for _, name := range wantFiles {
		if _, ok := got[name]; !ok {
			t.Errorf("no file %s", name)
		}
	}
	all := ""
	for _, content := range got {
		all += content
	}
	if strings.Contains(all, "adopt:") {
		t.Error("adopt is written with --no-adopt")
	}
	// Defaults are left out; what another tool could misread is quoted.
	for _, unwanted := range []string{"trackingMode: quantity", "isTemplate: false", "isPurchaseable: true", `packQuantity: "1"`, "description: \"\""} {
		if strings.Contains(all, unwanted) {
			t.Errorf("a default is written: %s", unwanted)
		}
	}
	for _, want := range []string{`mpn: "0805"`, `sku: "2026-01-02"`, `gtin: "012345678905"`, `- "no"`, `value: "1e3"`, "key: widget-0805\n",
		"key: widget-0805-2\n", "key: widget-2026-01-02\n", "key: manufacturer-part-", "key: supplier-part-"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in the files", want)
		}
	}

	// The same data gives the same files.
	again := emptyDir(t)
	expect(t, run(from.env(), "export", "--dir", again, "--no-adopt"), exitOK)
	if a := files(t, again); len(a) != len(got) || !slices.Equal(sortedValues(a), sortedValues(got)) {
		t.Error("a second export differs")
	}

	from.call("DELETE", "/supplier-parts/"+d.orphan, nil, 1) // not in the files
	to := newServer(t)
	expect(t, run(to.env(), "apply", "--dir", dir, "--version", "1"), exitOK)
	a, b := from.snapshot(), to.snapshot()
	if !slices.Equal(a, b) {
		for _, x := range a {
			if !slices.Contains(b, x) {
				t.Errorf("only in the original: %s", x)
			}
		}
		for _, x := range b {
			if !slices.Contains(a, x) {
				t.Errorf("only in the copy: %s", x)
			}
		}
	}
	// Without adopt they cannot be applied where they came from.
	expect(t, run(from.env(), "preview", "--dir", dir), exitData, "(duplicate)")
}

func sortedValues(m map[string]string) []string {
	var out []string
	for k, v := range m {
		out = append(out, k+"\n"+v)
	}
	slices.Sort(out)
	return out
}

func TestExportByCategory(t *testing.T) {
	s := newServer(t)
	d := fill(s)
	dir := emptyDir(t)
	expect(t, run(s.env(), "export", "--dir", dir, "--category", d.lower), exitOK,
		"wrote 4 files: 2 categories, 0 parameter templates, 1 companies, 1 parts (with 1 manufacturer parts and 0 supplier parts)")
	expect(t, run(s.env(), "export", "--dir", emptyDir(t), "--category", "ffffffffffffffffffffffff"), exitFailed, "no category")
	// Existing files are kept, and their names and keys are not used again.
	dir = emptyDir(t)
	put(t, dir, "companies/acme.yaml", "key: mine\nname: Mine\nisSupplier: true\n")
	expect(t, run(s.env(), "export", "--dir", dir, "--category", d.lower), exitOK)
	got := files(t, dir)
	if !strings.Contains(got["companies/acme.yaml"], "key: mine") || !strings.Contains(got["companies/acme-2.yaml"], "key: acme-2") {
		t.Errorf("files: %v", got)
	}
}

func TestExportOverTheSourcesData(t *testing.T) {
	s := newServer(t)
	dir := sample(t)
	expect(t, run(s.env(), "apply", "--dir", dir, "--version", "1"), exitOK)
	id := func(path, name string) string {
		for _, o := range s.items(path) {
			if o["name"] == name {
				return o["id"].(string)
			}
		}
		t.Fatalf("no %s", name)
		return ""
	}
	resistors := id("/categories", "Resistors")
	part := s.create("/parts", obj{"name": "10k resistor 0402", "categoryId": resistors,
		"parameters": []obj{{"templateId": id("/parameter-templates", "Package"), "value": "0603"}}})
	shop := id("/companies", "Corner Shop")
	s.create("/parts/"+part+"/supplier-parts", obj{"companyId": shop, "sku": "local"})
	s.create("/parts/"+id("/parts", "10k resistor 0402")+"/manufacturer-parts",
		obj{"companyId": id("/companies", "Acme"), "mpn": "second"})

	expect(t, run(s.env(), "export", "--dir", dir), exitOK, "not written:", "add it there",
		"wrote 1 files: 0 categories, 0 parameter templates, 0 companies, 1 parts")
	got := files(t, dir)["parts/electronics/resistors/10k-resistor-0402.yaml"]
	for _, want := range []string{"category: resistors", "template: package", "company: corner-shop", `key: "10k-resistor-0402-local"`} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in %s", want, got)
		}
	}
}

func TestExportRefusesBrokenSets(t *testing.T) {
	s := newServer(t)
	d := fill(s)

	// An active variant of an inactive template part.
	s.call("POST", "/parts/"+d.template+"/deactivate", nil, 1)
	// A part in a category of another source.
	state := obj{"categories": []obj{{"key": "theirs", "path": "c.yaml", "name": "Theirs"}},
		"parameterTemplates": []any{}, "companies": []any{}, "parts": []any{}}
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	cl, err := newClient(func(k string) (string, bool) { v, ok := s.env()[k]; return v, ok }, &redactor{})
	if err != nil {
		t.Fatal(err)
	}
	var rep obj
	if err := cl.call(t.Context(), requestTimeout, http.MethodPut, "/external-sources/other/state", raw,
		map[string]string{"If-Match": `"1"`}, &rep); err != nil {
		t.Fatal(err)
	}
	var theirs string
	for _, c := range s.items("/categories") {
		if c["name"] == "Theirs" {
			theirs = c["id"].(string)
		}
	}
	s.create("/parts", obj{"name": "Guest", "categoryId": theirs})

	dir := emptyDir(t)
	expect(t, run(s.env(), "export", "--dir", dir), exitData,
		"is a variant of the inactive part", "which the source other manages", "nothing was written")
	if got := files(t, dir); len(got) != 0 {
		t.Errorf("written: %v", got)
	}
}
