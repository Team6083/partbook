package httpx_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/team6083/partbook/internal/apierr"
	"github.com/team6083/partbook/internal/httpx"
	"github.com/team6083/partbook/internal/optional"
	"github.com/team6083/partbook/internal/requestid"
)

func errCode(t *testing.T, body []byte) string {
	t.Helper()
	var b struct {
		Error struct {
			Code    string         `json:"code"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatalf("not an error body: %s", body)
	}
	if b.Error.Details == nil {
		t.Fatalf("details missing: %s", body)
	}
	return b.Error.Code
}

func TestRequestID(t *testing.T) {
	var seen string
	h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { seen = requestid.From(r.Context()) }), httpx.RequestID())

	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-ID", "client-id-1")
	h.ServeHTTP(rec, req)
	if seen != "client-id-1" || rec.Header().Get("X-Request-ID") != "client-id-1" {
		t.Errorf("seen=%q header=%q", seen, rec.Header().Get("X-Request-ID"))
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if len(seen) != 32 || rec.Header().Get("X-Request-ID") != seen {
		t.Errorf("generated id %q header %q", seen, rec.Header().Get("X-Request-ID"))
	}

	// Unusable ids (too long, control characters) are replaced.
	for _, bad := range []string{strings.Repeat("a", 129), "has space", "tab\there"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest("GET", "/", nil)
		req.Header["X-Request-Id"] = []string{bad}
		h.ServeHTTP(rec, req)
		if seen == bad || len(seen) != 32 {
			t.Errorf("bad id %q was kept: %q", bad, seen)
		}
	}
}

func TestRecover(t *testing.T) {
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.DiscardHandler)) })

	h := httpx.Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("secret internal detail") }),
		httpx.RequestID(), httpx.Instrument(httpx.InstrumentOptions{Logger: slog.New(slog.DiscardHandler)}), httpx.Recover())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("X-Request-ID", "rid-9")
	h.ServeHTTP(rec, req)

	if rec.Code != 500 || errCode(t, rec.Body.Bytes()) != "internal_error" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("panic detail leaked to client: %s", rec.Body)
	}
	if !strings.Contains(logs.String(), "secret internal detail") || !strings.Contains(logs.String(), "rid-9") {
		t.Errorf("panic not logged with request id: %s", logs.String())
	}
}

func TestInternalErrorNeverLeaks(t *testing.T) {
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.DiscardHandler)) })
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil).WithContext(requestid.With(t.Context(), "rid-1"))
	apierr.Write(rec, req, io.ErrUnexpectedEOF)
	if rec.Code != 500 || strings.Contains(rec.Body.String(), "EOF") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(logs.String(), "unexpected EOF") || !strings.Contains(logs.String(), "rid-1") {
		t.Errorf("cause not logged: %s", logs.String())
	}
}

func TestVersionHeaders(t *testing.T) {
	h := httpx.Chain(http.NotFoundHandler(), httpx.VersionHeaders("1.0.0", "deadbee"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	if rec.Header().Get("X-App-Version") != "1.0.0" || rec.Header().Get("X-App-Commit") != "deadbee" ||
		rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("%v", rec.Header())
	}
}

func TestMaxBody(t *testing.T) {
	const limit = 100
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var v map[string]any
		if err := httpx.DecodeJSON(r, &v); err != nil {
			apierr.Write(w, r, err)
			return
		}
		w.WriteHeader(204)
	})
	h := httpx.Chain(handler, httpx.MaxBody(limit))

	// Declared Content-Length over the cap: rejected before reading.
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"a":"`+strings.Repeat("x", 200)+`"}`)))
	if rec.Code != 413 || errCode(t, rec.Body.Bytes()) != "payload_too_large" {
		t.Errorf("content-length: %d %s", rec.Code, rec.Body)
	}

	// Unknown length (chunked): cut off while decoding.
	req := httptest.NewRequest("POST", "/", io.NopCloser(strings.NewReader(`{"a":"`+strings.Repeat("x", 200)+`"}`)))
	req.ContentLength = -1
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 413 || errCode(t, rec.Body.Bytes()) != "payload_too_large" {
		t.Errorf("chunked: %d %s", rec.Code, rec.Body)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"a":1}`)))
	if rec.Code != 204 {
		t.Errorf("small body: %d %s", rec.Code, rec.Body)
	}
}

func TestDecodeJSONErrors(t *testing.T) {
	for _, body := range []string{``, `{`, `{"a":1} {"b":2}`, `[1] x`} {
		var v any
		err := httpx.DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader(body)), &v)
		ae := apierr.From(err)
		if err == nil || ae.Status != 400 {
			t.Errorf("%q: %v", body, err)
		}
	}
	var s struct{ A int }
	err := httpx.DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader(`{"A":1,"B":2}`)), &s)
	if err == nil {
		t.Error("unknown field accepted")
	}
}

func TestCORS(t *testing.T) {
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })

	// Not configured: no CORS headers at all.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://app.example.com")
	httpx.Chain(next, httpx.CORS(nil)).ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "" || rec.Header().Get("Vary") != "" {
		t.Errorf("CORS headers without configuration: %v", rec.Header())
	}

	h := httpx.Chain(next, httpx.CORS([]string{"https://app.example.com"}))

	// Allowed origin on a normal request.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Origin", "https://app.example.com")
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" ||
		rec.Header().Get("Access-Control-Expose-Headers") != "X-App-Version, X-App-Commit, X-Request-ID, ETag, Location" ||
		rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("%v", rec.Header())
	}

	// Preflight.
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("OPTIONS", "/", nil)
	req.Header.Set("Origin", "https://app.example.com")
	req.Header.Set("Access-Control-Request-Method", "PATCH")
	h.ServeHTTP(rec, req)
	if rec.Code != 204 || rec.Header().Get("Access-Control-Max-Age") != "600" ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Methods"), "PATCH") ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Authorization") ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "If-Match") ||
		!strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "If-None-Match") ||
		rec.Header().Get("Access-Control-Allow-Credentials") != "" {
		t.Errorf("preflight: %d %v", rec.Code, rec.Header())
	}

	// Near-miss origins are not allowed (exact match only).
	for _, o := range []string{"https://app.example.com:8443", "http://app.example.com", "https://APP.example.com", "https://evil.com", "null"} {
		rec = httptest.NewRecorder()
		req = httptest.NewRequest("GET", "/", nil)
		req.Header.Set("Origin", o)
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Errorf("origin %q allowed", o)
		}
	}
}

func TestAccessLog(t *testing.T) {
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	var observed []httpx.Observation
	mux := http.NewServeMux()
	mux.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, r *http.Request) {
		httpx.LabelRoute(r)
		w.WriteHeader(201)
	})
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) { httpx.LabelRoute(r) })
	h := httpx.Chain(mux, httpx.RequestID(), httpx.Instrument(httpx.InstrumentOptions{
		Logger:  logger,
		Observe: func(o httpx.Observation) { observed = append(observed, o) },
		SkipLog: func(r *http.Request, status int) bool { return status < 400 && httpx.IsHealthPath(r.URL.Path) },
	}))

	req := httptest.NewRequest("GET", "/things/42?token=supersecret&q=x", nil)
	req.Header.Set("Authorization", "Bearer eyJhbGciOi.secret.token")
	req.Header.Set("X-Request-ID", "rid-7")
	h.ServeHTTP(httptest.NewRecorder(), req)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/healthz", nil))   // skipped
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/missing/9", nil)) // unmatched

	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 log lines (health skipped), got %d:\n%s", len(lines), logs.String())
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["msg"] != "http_request" || rec["method"] != "GET" || rec["route"] != "GET /things/{id}" ||
		rec["status"] != float64(201) || rec["request_id"] != "rid-7" {
		t.Errorf("unexpected record: %v", rec)
	}
	if d, ok := rec["duration_ms"].(float64); !ok || d != float64(int64(d)) {
		t.Errorf("duration_ms must be an integer: %v", rec["duration_ms"])
	}
	for _, leak := range []string{"supersecret", "token=", "eyJhbGci", "Bearer", "/things/42", "q=x"} {
		if strings.Contains(logs.String(), leak) {
			t.Errorf("log leaks %q:\n%s", leak, logs.String())
		}
	}
	if len(observed) != 3 || observed[0].Route != "GET /things/{id}" || observed[2].Route != "unmatched" || observed[2].Status != 404 {
		t.Errorf("observations: %+v", observed)
	}
}

type unknownEmbedded struct {
	Name   string        `json:"name"`
	Hidden []unknownLeaf `json:"items"`
}

type unknownLeaf struct {
	Old int `json:"old"`
}

type unknownTarget struct {
	unknownEmbedded
	Items []*struct {
		Value string `json:"value"`
	} `json:"items"` // shadows unknownEmbedded.Hidden
	Opt   optional.Optional[unknownLeaf] `json:"opt"`
	Ptr   *unknownLeaf                   `json:"ptr"`
	ByKey map[string]unknownLeaf         `json:"byKey"`
}

func TestDecodeJSONUnknownFieldPaths(t *testing.T) {
	tests := []struct {
		body string
		want []string
	}{
		{`{"x":1}`, []string{"x"}},
		{`{"NAME":"n","Items":[{"VALUE":"v"}]}`, nil}, // case-insensitive, like encoding/json
		{`{"z":1,"items":[{"value":"a"},{"old":1,"b":2}],"ptr":{"old":1,"new":2},"a":3}`,
			[]string{"z", "items[1].old", "items[1].b", "ptr.new", "a"}},
		{`{"byKey":{"k":{"q":1}},"opt":{"old":1,"whatever":2},"x":null}`, []string{"byKey.k.q", "opt.whatever", "x"}},
		{`{"unknownEmbedded":{}}`, []string{"unknownEmbedded"}},
	}
	for _, tt := range tests {
		var v unknownTarget
		err := httpx.DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader(tt.body)), &v)
		if tt.want == nil {
			if err != nil {
				t.Errorf("%s: %v", tt.body, err)
			}
			continue
		}
		fields, _ := apierr.From(err).Details["fields"].([]apierr.FieldError)
		var got []string
		for _, f := range fields {
			got = append(got, f.Field)
			if f.Code != "unknown_field" {
				t.Errorf("%s: code %s", tt.body, f.Code)
			}
		}
		if !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: fields %v, want %v", tt.body, got, tt.want)
		}
	}
}

// A value of the wrong JSON type is a field error in the terms of the API.
func TestDecodeJSONWrongType(t *testing.T) {
	type Base struct {
		Flag bool `json:"flag"`
	}
	type item struct {
		Value string  `json:"value"`
		Ratio float64 `json:"ratio"`
	}
	type body struct {
		Base
		Name  string                  `json:"name"`
		Count *int                    `json:"count"`
		Items []item                  `json:"items"`
		One   *item                   `json:"one"`
		Opt   optional.Optional[int]  `json:"opt"`
		Deep  optional.Optional[item] `json:"deep"`
		Map   map[string]string       `json:"map"`
	}
	for _, tc := range []struct{ body, field, message string }{
		{`{"name":1}`, "name", "must be a string"},
		{`{"count":"1"}`, "count", "must be a number"},
		{`{"count":1.5}`, "count", "must be a whole number"},
		{`{"flag":"yes"}`, "flag", "must be true or false"},
		{`{"items":{}}`, "items", "must be a list"},
		{`{"items":[1]}`, "items", "must be an object"},
		{`{"items":[{},{"value":2}]}`, "items.value", "must be a string"},
		{`{"one":{"ratio":"x"}}`, "one.ratio", "must be a number"},
		{`{"one":[]}`, "one", "must be an object"},
		{`{"opt":true}`, "opt", "must be a number"},
		{`{"deep":{"value":false}}`, "deep.value", "must be a string"},
		{`{"deep":""}`, "deep", "must be an object"},
		{`{"map":1}`, "map", "must be an object"},
		{`[]`, "", "the request body must be an object"},
		{`"x"`, "", "the request body must be an object"},
	} {
		var v body
		err := httpx.DecodeJSON(httptest.NewRequest("POST", "/", strings.NewReader(tc.body)), &v)
		var ae *apierr.Error
		if !errors.As(err, &ae) || ae.Status != 400 || ae.Code != "invalid_request" {
			t.Errorf("%s: %v", tc.body, err)
			continue
		}
		if tc.field == "" {
			if ae.Message != tc.message || ae.Details["fields"] != nil {
				t.Errorf("%s: %q %v", tc.body, ae.Message, ae.Details)
			}
			continue
		}
		want := []apierr.FieldError{{Field: tc.field, Code: "invalid", Message: tc.message}}
		if !reflect.DeepEqual(ae.Details["fields"], want) || strings.Contains(ae.Message, "Go ") {
			t.Errorf("%s: %q %#v, want %#v", tc.body, ae.Message, ae.Details["fields"], want)
		}
	}
}
