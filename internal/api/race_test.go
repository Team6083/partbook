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
