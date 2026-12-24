package syncrepo_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/external"
	"github.com/team6083/partbook/internal/syncrepo"
)

const marker = "formatVersion: 1\nsource: repo\n"

// tree writes files into a new data directory that has a marker.
func tree(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	if _, ok := files[syncrepo.MarkerFile]; !ok {
		put(t, dir, syncrepo.MarkerFile, marker)
	}
	for name, content := range files {
		put(t, dir, name, content)
	}
	return dir
}

func put(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func problems(t *testing.T, dir string) []string {
	t.Helper()
	r, err := syncrepo.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range r.Check() {
		out = append(out, p.String())
	}
	return out
}

func TestMarker(t *testing.T) {
	for name, tt := range map[string]struct{ content, want string }{
		"missing":       {"", "not a data directory"},
		"empty":         {" ", "empty"},
		"version":       {"formatVersion: 2\nsource: repo\n", "formatVersion must be 1"},
		"no version":    {"source: repo\n", "formatVersion must be 1"},
		"quoted number": {"formatVersion: \"1\"\nsource: repo\n", "whole number"},
		"source":        {"formatVersion: 1\nsource: My Repo\n", "source name"},
		"no source":     {"formatVersion: 1\n", "source name"},
		"unknown field": {marker + "extra: 1\n", "unknown field"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.content != "" {
				put(t, dir, syncrepo.MarkerFile, tt.content)
			}
			if _, err := syncrepo.Load(dir); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		put(t, dir, "real", marker)
		if err := os.Symlink("real", filepath.Join(dir, syncrepo.MarkerFile)); err != nil {
			t.Fatal(err)
		}
		if _, err := syncrepo.Load(dir); err == nil {
			t.Error("a symlinked marker was read")
		}
	})
}

func TestLayout(t *testing.T) {
	dir := tree(t, map[string]string{
		"categories/a/b/deep.yaml": "key: deep\nname: Deep\n",
		"parts/anything/p.yaml":    "key: p\nname: P\ncategory: deep\n",
		"README.md":                "ignored",
		"parts/notes.txt":          "ignored",
		"parts/p.yaml.bak":         "ignored: [",
		"other/x.yaml":             "ignored: [",
	})
	r, err := syncrepo.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Check(); len(got) != 0 {
		t.Fatalf("problems: %v", got)
	}
	// Missing folders are empty lists, which the server requires to be sent.
	if r.Source != "repo" || r.State.Companies == nil || r.State.ParameterTemplates == nil ||
		len(r.State.Categories) != 1 || len(r.State.Parts) != 1 {
		t.Fatalf("%+v", r)
	}
	if r.State.Categories[0].Path != "categories/a/b/deep.yaml" || r.State.Parts[0].Path != "parts/anything/p.yaml" {
		t.Errorf("paths: %q %q", r.State.Categories[0].Path, r.State.Parts[0].Path)
	}
}

func TestFileProblems(t *testing.T) {
	const cat = "key: c\nname: C\n"
	for name, tt := range map[string]struct {
		file, content string
		want          []string // substrings of the only problem
	}{
		"unknown field":  {"categories/c.yaml", cat + "nmae: x\n", []string{"categories/c.yaml: [c] nmae:", "line 3", "unknown field"}},
		"path field":     {"categories/c.yaml", cat + "path: x\n", []string{"path: line 3: unknown field"}},
		"nested unknown": {"categories/c.yaml", cat + "parameters:\n  - tmpl: x\n    template: ok\n    required: true\n", []string{"parameters[0].tmpl:", "unknown field"}},
		"duplicate key":  {"categories/c.yaml", cat + "name: D\n", []string{"name:", "line 3", "written twice"}},
		"two documents":  {"categories/c.yaml", cat + "---\nkey: d\nname: D\n", []string{"several YAML documents"}},
		"trailing ---":   {"categories/c.yaml", cat + "---\n", []string{"several YAML documents"}},
		"empty":          {"categories/c.yaml", "", []string{"categories/c.yaml: the file is empty"}},
		"comment only":   {"categories/c.yaml", "# nothing\n", []string{"the file is empty"}},
		"syntax":         {"categories/c.yaml", "key: c\nname: a: b\n", []string{"categories/c.yaml:", "line 2"}},
		"not a mapping":  {"categories/c.yaml", "- a\n", []string{"must be a mapping"}},
		"yml":            {"categories/c.yml", cat, []string{"categories/c.yml: record files must be named *.yaml"}},
		"json":           {"companies/c.json", "{}", []string{"must be named *.yaml"}},
		"upper case":     {"parts/sub/c.YAML", cat, []string{"must be named *.yaml"}},
		"folder case":    {"Parts/c.yaml", cat, []string{"Parts: the folder must be named parts"}},
		"folder is file": {"companies", "x", []string{"companies: must be a folder"}},
		"wrong bool":     {"companies/c.yaml", "key: c\nname: C\nisSupplier: true\nisManufacturer: yes\n", []string{"isManufacturer:", "true or false"}},
		"wrong list":     {"categories/c.yaml", cat + "parameters: x\n", []string{"parameters:", "must be a list"}},
		"wrong string":   {"categories/c.yaml", "key: c\nname: [a]\n", []string{"name:", "must be a string"}},
		"null item":      {"categories/c.yaml", cat + "parameters:\n  - ~\n", []string{"parameters[0]:", "must not be null"}},
		"null choice":    {"templates/t.yaml", "key: t\nname: T\ntype: choice\nchoices: [a, null]\n", []string{"choices[1]:", "null"}},
		"tag":            {"categories/c.yaml", "key: c\nname: !!binary aGk=\n", []string{"tags are not supported"}},
		"merge key":      {"categories/c.yaml", "<<: {name: C}\nkey: c\nname: C\n", []string{"unknown field"}},
		"rule":           {"categories/c.yaml", "key: c\nname: ' C'\n", []string{"categories/c.yaml: [c] name:", "whitespace"}},
	} {
		t.Run(name, func(t *testing.T) {
			got := problems(t, tree(t, map[string]string{tt.file: tt.content, "templates/ok.yaml": "key: ok\nname: OK\ntype: text\n"}))
			if len(got) != 1 {
				t.Fatalf("problems: %q", got)
			}
			for _, w := range tt.want {
				if !strings.Contains(got[0], w) {
					t.Errorf("%q does not contain %q", got[0], w)
				}
			}
		})
	}
}

func TestNullIsNotAValue(t *testing.T) {
	for _, null := range []string{"", " ~", " null", " Null"} {
		got := problems(t, tree(t, map[string]string{
			"categories/c.yaml": "key: c\nname:" + null + "\n",
		}))
		if len(got) != 1 || !strings.Contains(got[0], "name:") {
			t.Errorf("name:%q gave %q", null, got)
		}
	}
}

func TestSymlinks(t *testing.T) {
	for _, link := range []string{"parts/link.yaml", "parts/dir", "companies", "parts/README.md"} {
		dir := tree(t, map[string]string{"elsewhere/p.yaml": "key: p\n"})
		p := filepath.Join(dir, filepath.FromSlash(link))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(dir, "elsewhere"), p); err != nil {
			t.Fatal(err)
		}
		if got := problems(t, dir); len(got) != 1 || got[0] != link+": symbolic links are not supported" {
			t.Errorf("%s: %q", link, got)
		}
	}
}

func TestUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	for _, name := range []string{"parts/p.yaml", "parts/sub"} {
		dir := tree(t, map[string]string{"parts/p.yaml": "key: p\n", "parts/sub/q.yaml": "key: q\n"})
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.Chmod(p, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(p, 0o755) })
		found := false
		for _, got := range problems(t, dir) {
			found = found || strings.HasPrefix(got, name+": cannot be read")
		}
		if !found {
			t.Errorf("%s: no problem", name)
		}
	}
}

// Every problem is reported at once, and a file that cannot be read does not
// turn the references to it into problems.
func TestAllProblemsAtOnce(t *testing.T) {
	got := problems(t, tree(t, map[string]string{
		"categories/broken.yaml": "key: broken\nname: a: b\n",
		"categories/c.yaml":      "key: c\nname: C\nparent: broken\n",
		"templates/t.yaml":       "key: t\nname: T\ntype: nope\n",
		"companies/x.yaml":       "key: c\nname: X\n",
		"parts/p.yaml":           "key: p\nname: P\ncategory: c\ncolour: red\ntrackingMode: nope\n",
	}))
	want := []string{"categories/broken.yaml:", "companies/x.yaml: [c]", "companies/x.yaml: [c]", "templates/t.yaml: [t] type:",
		"parts/p.yaml: [p] colour:", "parts/p.yaml: [p] trackingMode:"}
	text := strings.Join(got, "\n")
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in\n%s", w, text)
		}
	}
	if strings.Contains(text, "parent") {
		t.Errorf("reference to the unreadable record reported:\n%s", text)
	}
}

func TestScalarsStayAsWritten(t *testing.T) {
	dir := tree(t, map[string]string{"parts/p.yaml": `key: p
name: no
description: 1_000
category: 2026-01-02
unit: on
parameters:
  - {template: a, value: 0805}
  - {template: b, value: 10.0}
  - {template: c, value: 1e3}
  - {template: d, value: 0x1F}
  - {template: e, value: True}
manufacturerParts:
  - {key: m, company: c, mpn: 0805}
supplierParts:
  - {key: s, company: c, sku: 2026-01-02, packQuantity: 1.50, gtin: 012345678905}
`})
	r, err := syncrepo.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Problems) != 0 {
		t.Fatal(r.Problems)
	}
	p := r.State.Parts[0]
	var values []string
	for _, v := range p.Parameters {
		values = append(values, v.Value)
	}
	got := append(values, p.Name, p.Description, p.Category, *p.Unit, p.ManufacturerParts[0].MPN,
		*p.SupplierParts[0].SKU, *p.SupplierParts[0].PackQuantity, *p.SupplierParts[0].GTIN)
	want := []string{"0805", "10.0", "1e3", "0x1F", "True", "no", "1_000", "2026-01-02", "on", "0805", "2026-01-02", "1.50", "012345678905"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

func TestMarshalRoundTrips(t *testing.T) {
	texts := []string{"no", "0805", "10.0", "1e3", "2026-01-02", "null", "~", "<<", "y", "1:30", "-", ": a", "# x",
		"two\nlines\n", "  indented\n\ttab", "crlf\r\n", "trailing ", "中文", "a\u2028b", "\x00", "'\"", strings.Repeat("long ", 60)}
	for _, s := range texts {
		v := s
		in := external.Part{Key: "k", Path: "x", Name: s, Description: s, Category: s, Unit: &v,
			Parameters: []external.ParameterValue{{Template: s, Value: s}}}
		data, err := syncrepo.Marshal(in)
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if s == "no" || s == "0805" {
			if !strings.Contains(string(data), `name: "`+s+`"`) {
				t.Errorf("%q is not quoted:\n%s", s, data)
			}
		}
	}
}

// Barcodes are digits with leading zeros, which other YAML tools would drop
// from an unquoted value.
func TestMarshalQuotesGTIN(t *testing.T) {
	for _, gtin := range []string{"012345678905", "00012345678905", "96385074"} {
		in := external.Part{Key: "k", SupplierParts: []external.SupplierPart{{Key: "s", Company: "c", GTIN: &gtin}}}
		data, err := syncrepo.Marshal(in)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `gtin: "`+gtin+`"`) {
			t.Errorf("%s is not quoted:\n%s", gtin, data)
		}
	}
}

func TestSample(t *testing.T) {
	r, err := syncrepo.Load("../../examples/sync-repo")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Check(); len(got) != 0 {
		t.Errorf("problems: %v", got)
	}
	if r.State.Count() == 0 {
		t.Error("no records")
	}
}

// A server that does not know gtin rejects it, even as null, so a state
// without barcodes must not mention it.
func TestStateWithoutGTIN(t *testing.T) {
	r, err := syncrepo.Load("../../examples/sync-repo")
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r.State)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"sku"`) || strings.Contains(string(data), "gtin") {
		t.Errorf("state: %s", data)
	}
}
