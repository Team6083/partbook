package api_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"
)

// callQuiet performs a request as the maintainer without failing the test,
// for use from goroutines (t.Fatal must not be called off the test goroutine).
func (e *env) callQuiet(method, path string, body any) (int, obj) {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer bob")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, req)
	var out obj
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

// A variant created while its template stops being a template must never
// survive both: LockReferenced makes the two transactions conflict, and the
// loser sees the winner's result.
func TestConcurrentVariantAndUntemplate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	for round := 0; round < 5; round++ {
		tmpl := e.newPart(fmt.Sprintf("t%d", round), cat, obj{"isTemplate": true})
		done := make(chan int, 2)
		go func() {
			code, _ := e.callQuiet("POST", "/parts", obj{"name": fmt.Sprintf("v%d", round), "categoryId": cat["id"], "variantOfId": tmpl["id"]})
			done <- code
		}()
		go func() {
			code, _ := e.callQuiet("PATCH", partPath(tmpl), obj{"version": 1, "isTemplate": false})
			done <- code
		}()
		<-done
		<-done
		got := e.ok(200, "GET", partPath(tmpl), nil)
		variants := e.ok(200, "GET", partPath(tmpl)+"/variants?status=all", nil)
		if n := len(variants["items"].([]any)); n > 0 && got["isTemplate"] != true {
			t.Fatalf("round %d: %d variants of a part that is no template", round, n)
		}
	}
}

// A company that stops being a supplier while a supplier part is created for
// it must never end up with both outcomes: the part creation locks the
// company (LockReferenced), the role removal replaces it, so they conflict
// and the loser sees the winner's result.
func TestConcurrentRoleRemovalAndSupplierPartCreate(t *testing.T) {
	e := newEnv(t)
	cat := e.category("c", nil)
	part := e.newPart("p", cat, nil)
	for round := 0; round < 8; round++ {
		co := e.company(fmt.Sprintf("co%d", round), true, true)
		type result struct {
			code int
			body obj
		}
		created := make(chan result, 1)
		removed := make(chan result, 1)
		go func() {
			code, body := e.callQuiet("POST", partPath(part)+"/supplier-parts", obj{"companyId": co["id"], "sku": fmt.Sprintf("sku%d", round)})
			created <- result{code, body}
		}()
		go func() {
			code, body := e.callQuiet("PATCH", path("/companies", co), obj{"version": 1, "isSupplier": false})
			removed <- result{code, body}
		}()
		c, r := <-created, <-removed
		if c.code == 201 && r.code == 200 {
			t.Fatalf("round %d: part created and role removed: %v %v", round, c.body, r.body)
		}
		if c.code != 201 && r.code != 200 {
			t.Fatalf("round %d: both failed: %d %v / %d %v", round, c.code, c.body, r.code, r.body)
		}
		got := e.ok(200, "GET", path("/companies", co), nil)
		cnt := len(e.ok(200, "GET", "/supplier-parts?status=all&companyId="+idOf(co), nil)["items"].([]any))
		if got["isSupplier"] != true && cnt > 0 {
			t.Fatalf("round %d: company lost isSupplier but has %d supplier parts", round, cnt)
		}
		if r.code == 409 {
			if code, _ := r.body["error"].(obj)["code"].(string); code != "in_use" {
				t.Fatalf("round %d: role removal failed with %v", round, r.body)
			}
		}
		if c.code != 201 && c.code != 400 {
			t.Fatalf("round %d: part creation failed with %d %v", round, c.code, c.body)
		}
	}
}
