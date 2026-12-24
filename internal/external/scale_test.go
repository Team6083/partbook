package external_test

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/team6083/partbook/internal/external"
)

// scaleState is n parts with 5 parameters, 1 manufacturer part and 1 supplier
// part each.
func scaleState(n int) external.State {
	var s external.State
	for i := range 20 {
		s.Categories = append(s.Categories, external.Category{Key: fmt.Sprintf("cat-%d", i), Path: fmt.Sprintf("categories/%d.yaml", i), Name: fmt.Sprintf("Category %d", i)})
	}
	for i := range 5 {
		key := fmt.Sprintf("tmpl-%d", i)
		s.ParameterTemplates = append(s.ParameterTemplates, external.ParameterTemplate{Key: key, Path: "templates/" + key + ".yaml", Name: key, Type: "number", Unit: ptr("ohm")})
		for j := range s.Categories {
			s.Categories[j].Parameters = append(s.Categories[j].Parameters, external.CategoryParameter{Template: key, Required: ptr(true)})
		}
	}
	for i := range 50 {
		s.Companies = append(s.Companies, external.Company{Key: fmt.Sprintf("co-%d", i), Path: fmt.Sprintf("companies/%d.yaml", i), Name: fmt.Sprintf("Company %d", i), IsManufacturer: true, IsSupplier: true})
	}
	for i := range n {
		key, co := fmt.Sprintf("part-%d", i), fmt.Sprintf("co-%d", i%50)
		p := external.Part{
			Key: key, Path: fmt.Sprintf("parts/%d/%s.yaml", i%20, key), Name: fmt.Sprintf("Part number %d", i), Category: fmt.Sprintf("cat-%d", i%20),
			ManufacturerParts: []external.ManufacturerPart{{Key: key + "-m", Company: co, MPN: fmt.Sprintf("MPN-%d", i)}},
			SupplierParts:     []external.SupplierPart{{Key: key + "-s", Company: co, ManufacturerPart: ptr(key + "-m"), SKU: ptr(fmt.Sprintf("SKU-%d", i))}},
		}
		for j := range 5 {
			p.Parameters = append(p.Parameters, external.ParameterValue{Template: fmt.Sprintf("tmpl-%d", j), Value: fmt.Sprint(i + j), Unit: ptr("ohm")})
		}
		s.Parts = append(s.Parts, p)
	}
	return s
}

// MongoDB aborts a transaction after 60 s by default; this measures how large
// a source can get. PARTBOOK_SCALE_TEST=1 runs it.
func TestScale(t *testing.T) {
	if os.Getenv("PARTBOOK_SCALE_TEST") != "1" {
		t.Skip("set PARTBOOK_SCALE_TEST=1")
	}
	for _, n := range []int{1000, 10000, 50000} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			e := newEnv(t)
			s := scaleState(n)
			b, err := json.Marshal(s)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("%d parts: state JSON %.1f MB", n, float64(len(b))/1e6)
			changed := scaleState(n)
			for i := 0; i < n; i += 100 {
				changed.Parts[i].Description = "changed"
				changed.Parts[i].ManufacturerParts[0].Description = "changed"
			}
			version := 1
			measure := func(name string, state external.State, preview bool) bool {
				start := time.Now()
				var rep *external.Report
				var err error
				if preview {
					rep, err = e.ext.Preview(e.ctx, actor, "repo", noLimit, state)
				} else {
					rep, err = e.ext.Apply(e.ctx, actor, "repo", version, noLimit, state)
				}
				d := time.Since(start).Round(time.Millisecond)
				if err != nil {
					t.Errorf("%d parts, %s: FAILED after %s: %v", n, name, d, err)
					return false
				}
				out, _ := json.Marshal(rep)
				t.Logf("%d parts, %s: %s, summary %+v, report %.1f MB", n, name, d, rep.Summary, float64(len(out))/1e6)
				if rep.Failed() {
					t.Errorf("%d parts, %s: errors", n, name)
					return false
				}
				version = rep.Version
				return true
			}
			measure("first preview", s, true)
			if !measure("first apply", s, false) {
				return
			}
			measure("unchanged apply", s, false)
			measure("1% preview", changed, true)
			measure("1% apply", changed, false)
		})
	}
}

// Adopting writes every record. PARTBOOK_SCALE_TEST=1 runs it.
func TestScaleAdopt(t *testing.T) {
	if os.Getenv("PARTBOOK_SCALE_TEST") != "1" {
		t.Skip("set PARTBOOK_SCALE_TEST=1")
	}
	e := newEnv(t)
	s := e.released(scaleState(20000))
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d records: state JSON %.1f MB", s.Count(), float64(len(b))/1e6)
	for _, preview := range []bool{true, false} {
		start := time.Now()
		var rep *external.Report
		if preview {
			rep, err = e.ext.Preview(e.ctx, actor, "repo", noLimit, s)
		} else {
			rep, err = e.ext.Apply(e.ctx, actor, "repo", e.version("repo"), noLimit, s)
		}
		d := time.Since(start).Round(time.Millisecond)
		if err != nil {
			t.Fatalf("preview %v: failed after %s: %v", preview, d, err)
		}
		out, _ := json.Marshal(rep)
		t.Logf("preview %v: %s, summary %+v, report %.1f MB", preview, d, rep.Summary, float64(len(out))/1e6)
		if rep.Summary.Adopt != s.Count() || rep.Failed() {
			t.Fatalf("not everything was adopted")
		}
	}
}
