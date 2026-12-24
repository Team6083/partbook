package synccli

import (
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// objects is every object by id, inactive ones included, with the bindings of
// the categories.
func (s *server) objects() map[string]obj {
	s.t.Helper()
	out := map[string]obj{}
	for _, path := range []string{
		"/categories", "/parameter-templates", "/companies", "/parts", "/manufacturer-parts", "/supplier-parts",
	} {
		for _, o := range s.items(path + "?status=all&limit=200") {
			if path == "/categories" {
				o["bindings"] = s.call("GET", path+"/"+o["id"].(string)+"/parameters", nil, 0)["items"]
			}
			out[o["id"].(string)] = o
		}
	}
	return out
}

// takenOver checks that the objects of before are those of after, and returns
// how many the source manages. Only what an adoption writes may differ.
func takenOver(t *testing.T, before, after map[string]obj) int {
	t.Helper()
	if len(after) != len(before) {
		t.Errorf("%d objects, were %d", len(after), len(before))
	}
	managed := 0
	for id, now := range after {
		was := before[id]
		if now["managedBy"] != nil {
			managed++
			if now["version"] != was["version"].(float64)+1 {
				t.Errorf("%s: version %v", id, now["version"])
			}
			for _, k := range []string{"version", "updatedAt", "updatedBy", "managedBy"} {
				now[k] = was[k]
			}
		}
		if !reflect.DeepEqual(now, was) {
			t.Errorf("changed:\n %v\n %v", was, now)
		}
	}
	return managed
}

func recordCount(t *testing.T, r result) int {
	t.Helper()
	_, rest, _ := strings.Cut(r.stdout, "check: ok, ")
	n, err := strconv.Atoi(strings.TrimSuffix(rest, " records\n"))
	if err != nil {
		t.Fatalf("no record count in %s", r.stdout)
	}
	return n
}

func TestExportAdoptsOnTheSameServer(t *testing.T) {
	s := newServer(t)
	fill(s)
	dir := emptyDir(t)
	r := run(s.env(), "export", "--dir", dir)
	expect(t, r, exitOK, "takes the objects over for good", "check: ok")
	n := recordCount(t, r)
	expect(t, run(nil, "check", "--dir", dir), exitOK)

	before := s.objects()
	report := filepath.Join(t.TempDir(), "report.md")
	expect(t, run(s.env(), "preview", "--dir", dir, "--max-removals", "0", "--markdown", report), exitOK,
		"create 0, adopt "+strconv.Itoa(n)+", update 0", "removals: 0 (maximum 0)", "\nadopt:\n")
	md := read(t, report)
	for _, want := range []string{"adopt " + strconv.Itoa(n) + ",", "### Taken over (" + strconv.Itoa(n) + ")", "for good"} {
		if !strings.Contains(md, want) {
			t.Errorf("no %q in\n%s", want, md)
		}
	}
	if after := s.objects(); !reflect.DeepEqual(before, after) {
		t.Fatal("preview wrote")
	}

	expect(t, run(s.env(), "apply", "--dir", dir, "--version", "1"), exitOK, "adopt "+strconv.Itoa(n), "now at version 2")
	if got := takenOver(t, before, s.objects()); got != n {
		t.Errorf("%d objects taken over, want %d", got, n)
	}

	expect(t, run(s.env(), "export", "--dir", dir), exitOK, "wrote 0 files", "check: ok")
	// Nor into an empty directory.
	expect(t, run(s.env(), "export", "--dir", emptyDir(t)), exitOK, "wrote 0 files")
	expect(t, run(s.env(), "apply", "--dir", dir, "--version", "2"), exitOK, "adopt 0,", "unchanged "+strconv.Itoa(n), "now at version 2")
}

func TestExportCategoryByCategory(t *testing.T) {
	s := newServer(t)
	d := fill(s)
	dir := emptyDir(t)
	for _, category := range []string{d.lower, d.resistors, d.root} {
		expect(t, run(s.env(), "export", "--dir", dir, "--category", category), exitOK, "check: ok")
	}
	expect(t, run(s.env(), "export", "--dir", dir, "--category", d.root), exitOK, "wrote 0 files")
	before := s.objects()
	expect(t, run(s.env(), "apply", "--dir", dir, "--version", "1"), exitOK, "create 0,", "now at version 2")
	takenOver(t, before, s.objects())
}

func TestExportNewPartNumberAndRefresh(t *testing.T) {
	s := newServer(t)
	d := fill(s)
	dir := emptyDir(t)
	expect(t, run(s.env(), "export", "--dir", dir), exitOK)
	first := files(t, dir)

	// A part number that appears later belongs into the file of its part.
	added := s.create("/parts/"+d.chinese+"/supplier-parts", obj{"companyId": d.shop, "sku": "later"})
	expect(t, run(s.env(), "export", "--dir", dir), exitOK, "not written:", "add it there",
		`with adopt: {id: "`+added+`", version: 1}`, "wrote 0 files")
	s.call("DELETE", "/supplier-parts/"+added, nil, 1)

	// Edits after the export are not overwritten.
	s.call("PATCH", "/parts/"+d.chinese, obj{"description": "edited"}, 1)
	s.call("PATCH", "/companies/"+d.shop, obj{"description": "also"}, 1)
	before := s.objects()
	report := filepath.Join(t.TempDir(), "report.md")
	expect(t, run(s.env(), "preview", "--dir", dir, "--markdown", report), exitData,
		"errors 2", "changed in partbook since it was exported", "(version_conflict)")
	expect(t, run(s.env(), "apply", "--dir", dir, "--version", "1"), exitData, "(version_conflict)")
	if !reflect.DeepEqual(before, s.objects()) {
		t.Fatal("a refused apply wrote")
	}

	// Delete the files and export again: same keys, current content. A file
	// that others refer to comes back with a category too.
	stale := []string{"companies/company-" + d.shop + ".yaml"}
	for name := range first {
		if strings.HasSuffix(name, "/part-"+d.chinese+".yaml") {
			stale = append(stale, name)
		}
	}
	for _, args := range [][]string{nil, {"--category", d.lower, "--category", d.resistors}} {
		for _, name := range stale {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(name))); err != nil {
				t.Fatal(err)
			}
		}
		expect(t, run(s.env(), append([]string{"export", "--dir", dir}, args...)...), exitOK, "wrote 2 files", "check: ok")
		got := files(t, dir)
		if len(got) != len(first) {
			t.Fatalf("%d files, were %d", len(got), len(first))
		}
		for _, name := range stale {
			want := strings.Replace(first[name], "version: 1\n", "version: 2\n", 1)
			for _, line := range strings.Split(want, "\n") {
				if !strings.Contains(got[name], line) {
					t.Errorf("%s: no line %q in\n%s", name, line, got[name])
				}
			}
		}
	}

	// A change of content is shown with the adoption.
	name := "companies/company-" + d.shop + ".yaml"
	put(t, dir, name, strings.Replace(files(t, dir)[name], "description: also", "description: rewritten", 1))
	r := run(s.env(), "preview", "--dir", dir, "--markdown", report)
	expect(t, r, exitOK, "\nadopt:\n", `description: "also" -> "rewritten"`)
	if md := read(t, report); !strings.Contains(md, "`description`: `\"also\"` → `\"rewritten\"`") ||
		strings.Index(md, "rewritten") > strings.Index(md, "electronics.yaml") {
		t.Errorf("report:\n%s", md)
	}
}
