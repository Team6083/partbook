package api_test

import (
	"fmt"
	"testing"
	"time"
)

// A batch at the default IMPORT_MAX_ITEMS (1000) must finish well inside
// MongoDB's default transaction lifetime (transactionLifetimeLimitSeconds, 60s).
func TestImportAtMaxItemsFitsInTransactionLifetime(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	e := newEnvLimit(t, 1000)
	cat := e.category("perf", nil)
	parts := make([]any, 0, 1000)
	parts = append(parts, obj{"ref": "tpl", "name": "tpl", "categoryId": cat["id"], "isTemplate": true})
	for i := 1; i < 900; i++ {
		parts = append(parts, obj{"ref": fmt.Sprintf("p%d", i), "name": fmt.Sprintf("part %d", i), "categoryId": cat["id"], "variantOfRef": "tpl"})
	}
	companies := []any{obj{"ref": "co", "name": "Shop", "isSupplier": true}}
	sps := make([]any, 0, 99)
	for i := 1; i < 100; i++ {
		sps = append(sps, obj{"partRef": fmt.Sprintf("p%d", i), "companyRef": "co", "sku": fmt.Sprintf("SKU-%d", i)})
	}
	body := obj{"parts": parts, "companies": companies, "supplierParts": sps}
	for _, dry := range []string{"true", "false"} {
		start := time.Now()
		code, out := e.call("POST", "/imports?dryRun="+dry, "bob", body)
		t.Logf("dryRun=%s: status %d in %s, summary %v", dry, code, time.Since(start), out["summary"])
		if code != 200 {
			t.Fatalf("status %d", code)
		}
		if d := time.Since(start); d > 30*time.Second {
			t.Fatalf("dryRun=%s took %s; too close to the 60s transaction lifetime", dry, d)
		}
	}
}
