package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"

	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
)

const sourcePath = "/external-sources/repo"

// emptyState is a state with every list present and empty.
func emptyState() obj {
	return obj{"categories": []any{}, "parameterTemplates": []any{}, "companies": []any{}, "parts": []any{}}
}

// categoryState is a state of n categories.
func categoryState(n int) obj {
	cats := []any{}
	for i := range n {
		key := fmt.Sprintf("c%d", i)
		cats = append(cats, obj{"key": key, "path": "c/" + key, "name": key})
	}
	s := emptyState()
	s["categories"] = cats
	return s
}

// fullState has a record of every type: six of them.
func fullState() obj {
	return obj{
		"categories": []any{obj{"key": "cat", "path": "c.yaml", "name": "Cat",
			"parameters": []any{obj{"template": "tmpl", "required": true}}}},
		"parameterTemplates": []any{obj{"key": "tmpl", "path": "t.yaml", "name": "Color", "type": "text"}},
		"companies":          []any{obj{"key": "co", "path": "co.yaml", "name": "Co", "isManufacturer": true, "isSupplier": true}},
		"parts": []any{obj{"key": "part", "path": "p.yaml", "name": "Part", "category": "cat",
			"parameters":        []any{obj{"template": "tmpl", "value": "red"}},
			"manufacturerParts": []any{obj{"key": "mp", "company": "co", "mpn": "m-1"}},
			"supplierParts":     []any{obj{"key": "sp", "company": "co", "manufacturerPart": "mp", "sku": "s-1"}}}},
	}
}

func (e *env) preview(query string, state any) obj {
	e.t.Helper()
	code, out := e.call("POST", sourcePath+"/preview"+query, "pat", state)
	if code != 200 {
		e.t.Fatalf("preview: %d %v", code, out)
	}
	return out
}

// apply applies state at etag and returns the status, body and new ETag.
func (e *env) apply(query, etag string, state any) (int, obj, string) {
	e.t.Helper()
	code, out, h := e.callFull("PUT", sourcePath+"/state"+query, "ann", state, map[string]string{"If-Match": etag})
	return code, out, h.Get("ETag")
}

func (e *env) applyOK(etag string, state any) (obj, string) {
	e.t.Helper()
	code, out, next := e.apply("", etag, state)
	if code != 200 {
		e.t.Fatalf("apply: %d %v", code, out)
	}
	return out, next
}

func TestExternalSourceRoles(t *testing.T) {
	e := newEnv(t)
	// token: status and code of GET, preview, apply; "" is success.
	type want struct {
		status int
		code   string
	}
	ok, forbidden := want{200, ""}, want{403, "forbidden"}
	anonymous, missing := want{401, "unauthenticated"}, want{403, "missing_role"}
	for token, wants := range map[string][3]want{
		"":      {anonymous, anonymous, anonymous},
		"dave":  {missing, missing, missing},
		"alice": {ok, forbidden, forbidden},
		"bob":   {ok, forbidden, forbidden},
		"carol": {ok, forbidden, forbidden},
		"pat":   {ok, ok, forbidden},
		"ann":   {ok, ok, ok},
	} {
		for i, q := range []struct {
			method, path string
			body         any
		}{
			{"GET", sourcePath, nil},
			{"POST", sourcePath + "/preview", emptyState()},
			{"PUT", sourcePath + "/state", emptyState()},
		} {
			code, out := e.callH(q.method, q.path, token, q.body, map[string]string{"If-Match": `"1"`})
			if wants[i] == ok {
				if code != 200 {
					t.Errorf("%q %s %s: %d %v", token, q.method, q.path, code, out)
				}
				continue
			}
			if code != wants[i].status || out["error"].(obj)["code"] != wants[i].code {
				t.Errorf("%q %s %s: %d %v, want %v", token, q.method, q.path, code, out, wants[i])
			}
		}
	}
	// The source roles give no maintainer or admin right.
	for _, token := range []string{"pat", "ann"} {
		code, out := e.call("POST", "/categories", token, obj{"name": "x"})
		errBody(t, code, 403, "forbidden", out)
		code, out = e.call("GET", "/audit-events", token, nil)
		errBody(t, code, 403, "forbidden", out)
		code, out = e.call("DELETE", "/categories/"+bson.NewObjectID().Hex(), token, nil)
		errBody(t, code, 403, "forbidden", out)
	}
}

func TestExternalSourceGetAndUnknown(t *testing.T) {
	e := newEnv(t)
	code, out, h := e.callFull("GET", sourcePath, "alice", nil, nil)
	want := obj{"name": "repo", "url": "https://git.example.com/data/blob/main", "version": float64(1)}
	if code != 200 || h.Get("ETag") != `"1"` || !reflect.DeepEqual(out, want) {
		t.Errorf("repo: %d %v %v", code, h.Get("ETag"), out)
	}
	code, out = e.call("GET", "/external-sources/other", "alice", nil)
	if code != 200 || out["url"] != nil || out["name"] != "other" {
		t.Errorf("other: %d %v", code, out)
	}
	for _, name := range []string{"nope", "Repo"} {
		p := "/external-sources/" + name
		code, out = e.call("GET", p, "alice", nil)
		errBody(t, code, 404, "not_found", out)
		code, out = e.callH("POST", p+"/preview", "pat", `{`, nil)
		errBody(t, code, 404, "not_found", out)
		code, out = e.callH("PUT", p+"/state", "ann", `{`, nil)
		errBody(t, code, 404, "not_found", out)
	}
}

// A source that was never applied has a version that an If-Match which cannot
// match does not equal.
func TestExternalSourceIfMatch(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct {
		header []string
		status int
		code   string
	}{
		{nil, 428, "if_match_required"},
		{[]string{"*"}, 428, "if_match_required"},
		{[]string{`"1", "2"`}, 400, "invalid_request"},
		{[]string{`1`}, 400, "invalid_request"},
	} {
		hdr := map[string]string{}
		if c.header != nil {
			hdr["If-Match"] = c.header[0]
		}
		// Checked before the body is read.
		for _, body := range []string{`{`, `{"nope":1}`, ``} {
			code, out := e.callH("PUT", sourcePath+"/state", "ann", body, hdr)
			errBody(t, code, c.status, c.code, out)
		}
	}
	before := e.dump()
	for _, tag := range []string{`W/"x"`, `W/"1"`, `"0"`, `"abc"`, `"2"`} {
		code, out, _ := e.apply("", tag, categoryState(1))
		if d := errBody(t, code, 412, "version_conflict", out); d["version"] != float64(1) {
			t.Errorf("%s: %v", tag, d)
		}
	}
	e.requireSame(before)
	if _, etag := e.applyOK(`"1"`, categoryState(1)); etag != `"2"` {
		t.Errorf("etag %s", etag)
	}
}

func TestExternalSourcePreviewAndApply(t *testing.T) {
	e := newEnv(t)
	before := e.dump()
	rep := e.preview("", fullState())
	if rep["dryRun"] != true || rep["version"] != float64(1) || rep["maxRemovals"] != float64(20) || rep["removals"] != float64(0) ||
		rep["summary"].(obj)["create"] != float64(6) {
		t.Fatalf("preview %v", rep)
	}
	e.requireSame(before)

	rep, etag := e.applyOK(`"1"`, fullState())
	if etag != `"2"` || rep["version"] != float64(2) || rep["dryRun"] != false {
		t.Fatalf("apply %s %v", etag, rep)
	}
	for _, it := range rep["items"].([]any) {
		m := it.(obj)
		if m["action"] != "create" || !reflect.DeepEqual(m["changes"], []any{}) || m["id"] == nil {
			t.Errorf("item %v", m)
		}
	}
	// The audit events keep what the report leaves out.
	events := e.audit(bson.D{})
	if len(events) != 6 {
		t.Fatalf("%d events", len(events))
	}
	for _, ev := range events {
		if ev.Actor != (store.Actor{ID: "sub-ann", Name: "Ann"}) || len(ev.Changes) == 0 {
			t.Errorf("event %+v", ev)
		}
	}

	rep, etag = e.applyOK(etag, fullState())
	if etag != `"2"` || rep["summary"].(obj)["unchanged"] != float64(6) || !reflect.DeepEqual(rep["items"], []any{}) {
		t.Errorf("unchanged %s %v", etag, rep)
	}
	changed := fullState()
	changed["parts"].([]any)[0].(obj)["name"] = "Renamed"
	rep, etag = e.applyOK(etag, changed)
	items := rep["items"].([]any)
	if etag != `"3"` || len(items) != 1 || !reflect.DeepEqual(items[0].(obj)["changes"],
		[]any{obj{"field": "name", "from": "Part", "to": "Renamed"}}) {
		t.Errorf("changed %s %v", etag, rep)
	}
	code, out, h := e.callFull("GET", sourcePath, "alice", nil, nil)
	if code != 200 || h.Get("ETag") != `"3"` || out["version"] != float64(3) {
		t.Errorf("get: %d %v", code, out)
	}
	code, out, _ = e.apply("", `"2"`, fullState())
	if d := errBody(t, code, 412, "version_conflict", out); d["version"] != float64(3) {
		t.Errorf("stale: %v", d)
	}
}

func TestExternalStateRejected(t *testing.T) {
	e := newEnv(t)
	before := e.dump()
	both := func(body any, status int, code string) []obj {
		t.Helper()
		var details []obj
		s, out := e.call("POST", sourcePath+"/preview", "pat", body)
		details = append(details, errBody(t, s, status, code, out))
		s, out, _ = e.apply("", `"1"`, body)
		return append(details, errBody(t, s, status, code, out))
	}
	all := map[string]string{"categories": "required", "parameterTemplates": "required", "companies": "required", "parts": "required"}
	for _, body := range []string{`{}`, `null`} {
		for _, d := range both(body, 400, "invalid_request") {
			if got := fieldCodes(d); !reflect.DeepEqual(got, all) {
				t.Errorf("%s: %v", body, got)
			}
		}
	}
	for _, list := range []string{"categories", "parameterTemplates", "companies", "parts"} {
		for _, null := range []bool{true, false} {
			s := emptyState()
			if null {
				s[list] = nil
			} else {
				delete(s, list)
			}
			for _, d := range both(s, 400, "invalid_request") {
				if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{list: "required"}) {
					t.Errorf("%s: %v", list, got)
				}
			}
		}
	}
	s := fullState()
	s["parts"].([]any)[0].(obj)["supplierParts"].([]any)[0].(obj)["price"] = 1
	for _, d := range both(s, 400, "invalid_request") {
		if got := fieldCodes(d); !reflect.DeepEqual(got, map[string]string{"parts[0].supplierParts[0].price": "unknown_field"}) {
			t.Errorf("unknown field: %v", got)
		}
	}
	both(`{`, 400, "invalid_request")
	for _, q := range []string{"x", "-1", "", "1.5"} {
		for _, req := range [][2]string{{"POST", "/preview"}, {"PUT", "/state"}} {
			// Checked before the body is read.
			code, out := e.callH(req[0], sourcePath+req[1]+"?maxRemovals="+q, "ann", `{`, map[string]string{"If-Match": `"1"`})
			d := errBody(t, code, 400, "invalid_request", out)
			if fieldCodes(d)["maxRemovals"] == "" {
				t.Errorf("maxRemovals=%q: %v", q, d)
			}
		}
	}
	e.requireSame(before)
}

// A report with errors is 200 from a preview and 400 from an apply, which
// writes nothing.
func TestExternalStateErrors(t *testing.T) {
	e := newEnv(t)
	_, etag := e.applyOK(`"1"`, categoryState(2))
	bad := categoryState(0)
	bad["categories"] = []any{obj{"key": "new", "path": "n", "name": "new"}, obj{"key": "bad", "path": "b", "name": "new"}}
	before := e.dump()
	rep := e.preview("?maxRemovals=0", bad)
	if rep["summary"].(obj)["errors"] != float64(1) || rep["removals"] != float64(2) {
		t.Errorf("preview %v", rep)
	}
	// The errors are reported rather than the removals.
	code, out, _ := e.apply("?maxRemovals=0", etag, bad)
	d := errBody(t, code, 400, "invalid_request", out)
	items := d["items"].([]any)
	if len(items) != 1 || items[0].(obj)["key"] != "bad" || d["summary"].(obj)["errors"] != float64(1) || d["summary"].(obj)["delete"] != float64(2) {
		t.Errorf("details %v", d)
	}
	e.requireSame(before)
}

func TestExternalRemovalLimit(t *testing.T) {
	check := func(t *testing.T, e *env, etag, query string, state obj, removals, limit int) {
		t.Helper()
		before := e.dump()
		rep := e.preview(query, state)
		if rep["removals"] != float64(removals) || rep["maxRemovals"] != float64(limit) {
			t.Errorf("preview %v %v", rep["removals"], rep["maxRemovals"])
		}
		code, out, _ := e.apply(query, etag, state)
		if removals <= limit {
			if code != 200 || out["removals"] != float64(removals) {
				t.Errorf("apply at the limit: %d %v", code, out)
			}
			return
		}
		d := errBody(t, code, 409, "too_many_removals", out)
		if d["removals"] != float64(removals) || d["maxRemovals"] != float64(limit) {
			t.Errorf("details %v", d)
		}
		e.requireSame(before)
	}
	t.Run("default", func(t *testing.T) {
		e := newEnv(t)
		_, etag := e.applyOK(`"1"`, categoryState(21))
		check(t, e, etag, "", categoryState(0), 21, 20)
		check(t, e, etag, "", categoryState(1), 20, 20)
	})
	// Deactivations and deletes count, nested records included: here the part,
	// its manufacturer part and supplier part, and an unused category.
	t.Run("nested", func(t *testing.T) {
		e := newEnv(t)
		full := fullState()
		full["categories"] = append(full["categories"].([]any), obj{"key": "spare", "path": "s.yaml", "name": "Spare"})
		_, etag := e.applyOK(`"1"`, full)
		rest := fullState()
		rest["parts"] = []any{}
		check(t, e, etag, "?maxRemovals=3", rest, 4, 3)
		check(t, e, etag, "?maxRemovals=0", rest, 4, 0)
		check(t, e, etag, "?maxRemovals=4", rest, 4, 4)
	})
}

func TestExternalRecordLimit(t *testing.T) {
	e := newEnvLimits(t, 1000, 6)
	over := fullState()
	over["companies"] = append(over["companies"].([]any), obj{"key": "co2", "path": "co2", "name": "Co2", "isSupplier": true})
	before := e.dump()
	s, out := e.call("POST", sourcePath+"/preview", "pat", over)
	d := errBody(t, s, 413, "payload_too_large", out)
	if d["items"] != float64(7) || d["maxItems"] != float64(6) {
		t.Errorf("details %v", d)
	}
	s, out, _ = e.apply("", `"1"`, over)
	errBody(t, s, 413, "payload_too_large", out)
	e.requireSame(before)
	e.applyOK(`"1"`, fullState())
}

func TestExternalBodyLimit(t *testing.T) {
	e := newEnv(t)
	body := func(pad int) string {
		return `{"categories":[],"parameterTemplates":[],"companies":[],` + strings.Repeat(" ", pad) + `"parts":[]}`
	}
	e.preview("", body(31<<20))
	for _, req := range [][2]string{{"POST", "/preview"}, {"PUT", "/state"}} {
		code, out := e.callH(req[0], sourcePath+req[1], "ann", body(32<<20), map[string]string{"If-Match": `"1"`})
		errBody(t, code, 413, "payload_too_large", out)
	}
}

// A run that is repeated after its transaction lifetime is over is given up
// with 504; an ordinary conflict within it is retried.
func TestExternalTransactionRetries(t *testing.T) {
	e := newEnv(t)
	_, etag := e.applyOK(`"1"`, categoryState(1))
	// hold keeps the source's record locked until the returned function runs.
	hold := func() (release func()) {
		t.Helper()
		locked, stop, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
		go func() {
			done <- e.st.WithTransaction(context.Background(), func(ctx context.Context) error {
				if _, err := e.st.LockSource(ctx, "repo"); err != nil {
					return err
				}
				close(locked)
				<-stop
				return nil
			})
		}()
		<-locked
		return func() {
			close(stop)
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}

	release := hold()
	time.AfterFunc(200*time.Millisecond, release)
	if _, next := e.applyOK(etag, categoryState(2)); next != `"3"` {
		t.Errorf("etag %s", next)
	}

	release = hold()
	e.ext.TxnLifetime = time.Nanosecond
	code, out, _ := e.apply("", `"3"`, categoryState(3))
	errBody(t, code, 504, "upstream_timeout", out)
	release()
	if msg := out["error"].(obj)["message"].(string); !strings.Contains(msg, "too large") {
		t.Errorf("message %q", msg)
	}
	if n := e.count(store.Categories); n != 2 {
		t.Errorf("%d categories", n)
	}
}

// MongoDB itself aborts a transaction that takes too long; its limit is
// lowered for this test.
func TestExternalTransactionTimeout(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	if os.Getenv(testutil.EnvMongoURI) != "" {
		t.Skip("changes a parameter of the whole server")
	}
	e := newEnv(t)
	limit := func(seconds int) {
		t.Helper()
		err := e.st.Client.Database("admin").RunCommand(context.Background(),
			bson.D{{Key: "setParameter", Value: 1}, {Key: "transactionLifetimeLimitSeconds", Value: seconds}}).Err()
		if err != nil {
			t.Fatal(err)
		}
	}
	limit(1)
	defer limit(60)
	e.ext.TxnLifetime = time.Second
	state := categoryState(0)
	var companies []any
	for i := range 40000 {
		key := fmt.Sprintf("co%d", i)
		companies = append(companies, obj{"key": key, "path": key, "name": key, "isSupplier": true})
	}
	state["companies"] = companies
	code, out, _ := e.apply("", `"1"`, state)
	errBody(t, code, 504, "upstream_timeout", out)
	limit(60)
	for _, c := range []string{store.Companies, store.AuditEvents, store.ExternalSources} {
		if n := e.count(c); n != 0 {
			t.Errorf("%s: %d documents", c, n)
		}
	}
}

// Measures a preview and an apply of a large source over HTTP.
// PARTBOOK_SCALE_TEST=1 runs it.
func TestExternalScale(t *testing.T) {
	if os.Getenv("PARTBOOK_SCALE_TEST") != "1" {
		t.Skip("set PARTBOOK_SCALE_TEST=1")
	}
	e := newEnv(t)
	srv := httptest.NewServer(e.h)
	defer srv.Close()

	// 20 categories, 5 templates, 50 companies and 19975 parts with a
	// manufacturer part and a supplier part each: 60000 records.
	const n = 19975
	state := func(description string) obj {
		var cats, tmpls, cos, parts []any
		var bindings []any
		for j := range 5 {
			key := fmt.Sprintf("tmpl-%d", j)
			tmpls = append(tmpls, obj{"key": key, "path": "templates/" + key + ".yaml", "name": key, "type": "number", "unit": "ohm"})
			bindings = append(bindings, obj{"template": key, "required": true})
		}
		for i := range 20 {
			cats = append(cats, obj{"key": fmt.Sprintf("cat-%d", i), "path": fmt.Sprintf("categories/%d.yaml", i),
				"name": fmt.Sprintf("Category %d", i), "parameters": bindings})
		}
		for i := range 50 {
			cos = append(cos, obj{"key": fmt.Sprintf("co-%d", i), "path": fmt.Sprintf("companies/%d.yaml", i),
				"name": fmt.Sprintf("Company %d", i), "isManufacturer": true, "isSupplier": true})
		}
		for i := range n {
			key, co := fmt.Sprintf("part-%d", i), fmt.Sprintf("co-%d", i%50)
			var values []any
			for j := range 5 {
				values = append(values, obj{"template": fmt.Sprintf("tmpl-%d", j), "value": fmt.Sprint(i + j), "unit": "ohm"})
			}
			p := obj{"key": key, "path": fmt.Sprintf("parts/%d/%s.yaml", i%20, key), "name": fmt.Sprintf("Part number %d", i),
				"category": fmt.Sprintf("cat-%d", i%20), "parameters": values,
				"manufacturerParts": []any{obj{"key": key + "-m", "company": co, "mpn": fmt.Sprintf("MPN-%d", i)}},
				"supplierParts":     []any{obj{"key": key + "-s", "company": co, "manufacturerPart": key + "-m", "sku": fmt.Sprintf("SKU-%d", i)}}}
			if i%100 == 0 {
				p["description"] = description
			}
			parts = append(parts, p)
		}
		return obj{"categories": cats, "parameterTemplates": tmpls, "companies": cos, "parts": parts}
	}
	measure := func(name, method, path, etag string, body obj) string {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(method, srv.URL+"/api/v1"+sourcePath+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer ann")
		if etag != "" {
			req.Header.Set("If-Match", etag)
		}
		start := time.Now()
		res, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = res.Body.Close() }()
		out, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		d := time.Since(start).Round(time.Millisecond)
		var rep struct{ Summary obj }
		_ = json.Unmarshal(out, &rep)
		t.Logf("%s: %d in %s, request %d bytes, response %d bytes, summary %v", name, res.StatusCode, d, len(raw), len(out), rep.Summary)
		if res.StatusCode != 200 {
			t.Fatalf("%s: %.2000s", name, out)
		}
		return res.Header.Get("ETag")
	}
	s, changed := state(""), state("changed")
	measure("first preview", "POST", "/preview", "", s)
	etag := measure("first apply", "PUT", "/state", `"1"`, s)
	measure("unchanged preview", "POST", "/preview", "", s)
	etag = measure("unchanged apply", "PUT", "/state", etag, s)
	measure("1% preview", "POST", "/preview", "", changed)
	etag = measure("1% apply", "PUT", "/state", etag, changed)
	// Without the parts: 59925 deactivations. The rest cannot go, because
	// inactive parts still refer to it.
	noParts := state("changed")
	noParts["parts"] = []any{}
	measure("no parts preview", "POST", "/preview", "", noParts)
	measure("no parts apply", "PUT", "/state?maxRemovals=60000", etag, noParts)
}

// A source takes over objects created through the API: their ids stay, the
// audit event records the new owner, and the API refuses to change them.
func TestExternalAdoption(t *testing.T) {
	e := newEnv(t)
	create := func(path string, body obj) obj {
		t.Helper()
		code, out := e.call("POST", path, "bob", body)
		if code != 201 {
			t.Fatalf("POST %s: %d %v", path, code, out)
		}
		return out
	}
	cat := create("/categories", obj{"name": "Cat"})
	co := create("/companies", obj{"name": "Co", "isSupplier": true})
	images := []any{obj{"url": "https://example.com/p.png", "alt": "front"}}
	links := []any{obj{"kind": "cad", "url": "https://example.com/p.step", "title": nil}}
	part := create("/parts", obj{"name": "Part", "categoryId": cat["id"], "images": images, "links": links})

	state := emptyState()
	adopting := func(o obj, version int) obj { return obj{"id": o["id"], "version": version} }
	state["categories"] = []any{obj{"key": "cat", "path": "c.yaml", "name": "Cat", "adopt": adopting(cat, 1)}}
	state["companies"] = []any{obj{"key": "co", "path": "co.yaml", "name": "Co", "isSupplier": true, "adopt": adopting(co, 1)}}
	state["parts"] = []any{obj{"key": "part", "path": "p.yaml", "name": "Renamed", "category": "cat", "images": images, "adopt": adopting(part, 1)}}

	before := e.dump()
	rep := e.preview("?maxRemovals=0", state)
	if rep["summary"].(obj)["adopt"] != float64(3) || rep["summary"].(obj)["create"] != float64(0) || rep["removals"] != float64(0) {
		t.Fatalf("preview %v", rep)
	}
	e.requireSame(before)

	// Changed since it was written down: an item error, not a 412.
	stale := emptyState()
	stale["companies"] = []any{obj{"key": "co", "path": "co.yaml", "name": "Co", "isSupplier": true, "adopt": adopting(co, 2)}}
	code, out, _ := e.apply("", `"1"`, stale)
	d := errBody(t, code, 400, "invalid_request", out)
	itemErr := d["items"].([]any)[0].(obj)["errors"].([]any)[0].(obj)
	if itemErr["code"] != "version_conflict" || itemErr["field"] != "adopt.version" || itemErr["details"].(obj)["version"] != float64(1) {
		t.Errorf("error %v", itemErr)
	}
	e.requireSame(before)

	events := len(e.audit(bson.D{}))
	_, etag := e.applyOK(`"1"`, state)
	if etag != `"2"` {
		t.Errorf("etag %s", etag)
	}
	for path, was := range map[string]obj{"/categories/": cat, "/companies/": co, "/parts/": part} {
		code, now := e.call("GET", path+was["id"].(string), "alice", nil)
		if code != 200 || now["id"] != was["id"] || now["createdAt"] != was["createdAt"] ||
			!reflect.DeepEqual(now["createdBy"], was["createdBy"]) || now["version"] != float64(2) || now["managedBy"] == nil {
			t.Errorf("%s: %d %v", path, code, now)
		}
		// Images go through the state; it has no links, so the part keeps its own.
		if path == "/parts/" && (!reflect.DeepEqual(now["images"], images) || !reflect.DeepEqual(now["links"], links)) {
			t.Errorf("images and links after adoption: %v %v", now["images"], now["links"])
		}
		code, out := e.callH("PATCH", path+was["id"].(string), "carol", obj{"name": "x"}, map[string]string{"If-Match": `"2"`})
		errBody(t, code, 409, "managed_externally", out)
	}
	added := e.audit(bson.D{})[events:]
	if len(added) != 3 {
		t.Fatalf("%d events", len(added))
	}
	for _, ev := range added {
		owner := false
		for _, c := range ev.Changes {
			owner = owner || strings.HasPrefix(c.Field, "managedBy") && c.From == nil
		}
		if ev.Action != store.ActionUpdate || !owner {
			t.Errorf("event %+v", ev)
		}
		for _, c := range ev.Changes {
			if strings.HasPrefix(c.Field, "links") {
				t.Errorf("adoption changed %+v", c)
			}
		}
	}

	// A later change of the record keeps them too.
	state["parts"].([]any)[0].(obj)["name"] = "Renamed again"
	rep, _ = e.applyOK(etag, state)
	if s := rep["summary"].(obj); s["update"] != float64(1) || strings.Contains(fmt.Sprint(rep["items"]), "links") {
		t.Errorf("report %v", rep)
	}
	if _, now := e.call("GET", "/parts/"+part["id"].(string), "alice", nil); now["name"] != "Renamed again" ||
		!reflect.DeepEqual(now["links"], links) {
		t.Errorf("after the next apply: %v %v", now["name"], now["links"])
	}
}
