package app_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/team6083/partbook/internal/app"
	"github.com/team6083/partbook/internal/config"
	"github.com/team6083/partbook/internal/roles"
	"github.com/team6083/partbook/internal/store"
	"github.com/team6083/partbook/internal/testutil"
	"go.mongodb.org/mongo-driver/v2/bson"
)

const audience = "partbook-api"

type idp struct {
	srv *httptest.Server
	key *rsa.PrivateKey
}

func newIdP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	i := &idp{key: key}
	mux := http.NewServeMux()
	mux.HandleFunc("/realms/test/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": i.issuer(), "jwks_uri": i.srv.URL + "/jwks"})
	})
	mux.HandleFunc("/jwks", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": "k1", "use": "sig", "alg": "RS256",
			"n": base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
		}}})
	})
	i.srv = httptest.NewServer(mux)
	t.Cleanup(i.srv.Close)
	return i
}

func (i *idp) issuer() string { return i.srv.URL + "/realms/test" }

func (i *idp) token(t *testing.T, realmRoles ...string) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
		"iss": i.issuer(), "aud": audience, "sub": "u1", "typ": "Bearer", "name": "Test User",
		"exp":          time.Now().Add(5 * time.Minute).Unix(),
		"realm_access": map[string]any{"roles": realmRoles},
	})
	tok.Header["kid"] = "k1"
	s, err := tok.SignedString(i.key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func testConfig(t *testing.T, i *idp, uri string) config.Config {
	t.Helper()
	l := func(s string) roles.List { r, _ := roles.Parse(s); return r }
	return config.Config{
		ListenAddr: "127.0.0.1:0", MetricsListenAddr: "127.0.0.1:0", ShutdownTimeout: 10 * time.Second,
		OIDCIssuer: i.issuer(), OIDCAudience: audience, OIDCClockSkew: time.Minute,
		MaintainerRoles: l("maint"), AdminRoles: l("admin"),
		MongoURI: uri, MongoDatabase: "x", ImportMaxItems: 1000,
	}
}

func status(t *testing.T, method, url, token string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServeLifecycle(t *testing.T) {
	old := app.ShutdownGrace
	app.ShutdownGrace = 700 * time.Millisecond
	t.Cleanup(func() { app.ShutdownGrace = old })

	i := newIdP(t)
	uri := testutil.NewURI(t)
	cfg := testConfig(t, i, uri)

	var logs bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	addrs := make(chan [2]net.Addr, 1)
	done := make(chan error, 1)
	go func() {
		done <- app.Serve(ctx, cfg, app.ServeOptions{
			Logger:   slog.New(slog.NewJSONHandler(&logs, nil)),
			Build:    app.BuildInfo{Version: "9.9.9", Commit: "cafe123"},
			OnListen: func(a, o net.Addr) { addrs <- [2]net.Addr{a, o} },
		})
	}()
	var a [2]net.Addr
	select {
	case a = <-addrs:
	case err := <-done:
		t.Fatalf("serve returned early: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("timeout waiting for listeners")
	}
	apiURL, opsURL := "http://"+a[0].String(), "http://"+a[1].String()

	// API.
	if code, _ := status(t, "GET", apiURL+"/api/v1/me", ""); code != 401 {
		t.Errorf("no token: %d", code)
	}
	code, body := status(t, "GET", apiURL+"/api/v1/me", i.token(t, "maint"))
	if code != 200 || !strings.Contains(body, `"isMaintainer":true`) || !strings.Contains(body, `"sub":"u1"`) {
		t.Errorf("me: %d %s", code, body)
	}
	if code, _ := status(t, "GET", apiURL+"/api/v1/unknown", ""); code != 404 {
		t.Errorf("unknown: %d", code)
	}
	resp, err := http.Get(apiURL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-App-Version") != "9.9.9" || resp.Header.Get("X-App-Commit") != "cafe123" {
		t.Errorf("version headers: %v", resp.Header)
	}

	// Ops. The API port does not serve ops endpoints and vice versa.
	if code, _ := status(t, "GET", opsURL+"/healthz", ""); code != 200 {
		t.Errorf("healthz %d", code)
	}
	if resp, err := http.Get(opsURL + "/healthz"); err != nil {
		t.Fatal(err)
	} else {
		_ = resp.Body.Close()
		if resp.Header.Get("X-App-Version") != "9.9.9" || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("ops response headers: %v", resp.Header)
		}
	}
	if code, _ := status(t, "GET", opsURL+"/readyz", ""); code != 200 {
		t.Errorf("readyz %d", code)
	}
	if code, _ := status(t, "GET", apiURL+"/readyz", ""); code != 404 {
		t.Errorf("readyz on api port: %d", code)
	}
	if code, _ := status(t, "GET", opsURL+"/api/v1/me", ""); code != 404 {
		t.Errorf("api on ops port: %d", code)
	}
	_, metrics := status(t, "GET", opsURL+"/metrics", "")
	if !strings.Contains(metrics, `partbook_http_requests_total{method="GET",route="GET /api/v1/me",status="200"} 1`) ||
		!strings.Contains(metrics, `route="unmatched",status="404"`) {
		t.Errorf("metrics missing request counters:\n%s", metrics)
	}

	// serve must not create indexes.
	st, err := store.Open(context.Background(), uri)
	if err != nil {
		t.Fatal(err)
	}
	names, _ := st.DB.ListCollectionNames(context.Background(), bson.D{})
	_ = st.Close(context.Background())
	if len(names) != 0 {
		t.Errorf("serve created collections: %v", names)
	}

	// Shutdown: readiness flips at once, API keeps serving during the grace.
	cancel()
	deadline := time.Now().Add(500 * time.Millisecond)
	for {
		code, _ := status(t, "GET", opsURL+"/readyz", "")
		if code == 503 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("readyz still %d after shutdown signal", code)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _ := status(t, "GET", apiURL+"/api/v1/me", i.token(t)); code != 200 && code != 403 {
		t.Errorf("api during grace: %d", code)
	}
	if code, _ := status(t, "GET", opsURL+"/healthz", ""); code != 200 {
		t.Errorf("healthz during grace: %d", code)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("serve returned %v after graceful shutdown", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve did not return")
	}
	if _, err := http.Get(apiURL + "/api/v1/me"); err == nil {
		t.Error("api still accepting connections after shutdown")
	}
	if !strings.Contains(logs.String(), `"msg":"http_request"`) {
		t.Errorf("no access log lines:\n%s", logs.String())
	}
}

func TestServeStartupErrors(t *testing.T) {
	i := newIdP(t)
	logger := slog.New(slog.DiscardHandler)

	t.Run("port in use", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		cfg := testConfig(t, i, testutil.NewURI(t))
		cfg.ListenAddr = ln.Addr().String()
		if err := app.Serve(context.Background(), cfg, app.ServeOptions{Logger: logger}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("ops port in use", func(t *testing.T) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = ln.Close() }()
		cfg := testConfig(t, i, testutil.NewURI(t))
		cfg.MetricsListenAddr = ln.Addr().String()
		if err := app.Serve(context.Background(), cfg, app.ServeOptions{Logger: logger}); err == nil {
			t.Fatal("expected error")
		}
	})
	t.Run("mongo unreachable", func(t *testing.T) {
		cfg := testConfig(t, i, "mongodb://127.0.0.1:1/x?serverSelectionTimeoutMS=300&connectTimeoutMS=300")
		if err := app.Serve(context.Background(), cfg, app.ServeOptions{Logger: logger}); err == nil {
			t.Fatal("expected error")
		}
	})
}

func TestMainExitCodes(t *testing.T) {
	var out, errb bytes.Buffer
	env := func(string) (string, bool) { return "", false }
	if code := app.Main([]string{"serve"}, env, &out, &errb, app.BuildInfo{}); code != 1 {
		t.Errorf("invalid config: exit %d", code)
	}
	if !strings.Contains(errb.String(), "MONGO_URI: required") || !strings.Contains(errb.String(), "OIDC_ISSUER: required") {
		t.Errorf("stderr: %s", errb.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout should stay empty on config failure: %s", out.String())
	}
	errb.Reset()
	if code := app.Main([]string{"bogus"}, env, &out, &errb, app.BuildInfo{}); code != 2 {
		t.Errorf("unknown command: exit %d", code)
	}
}

func TestMigrateCommand(t *testing.T) {
	i := newIdP(t)
	uri := testutil.NewURI(t)
	env := map[string]string{
		"OIDC_ISSUER": i.issuer(), "OIDC_AUDIENCE": audience, "MAINTAINER_ROLES": "m", "ADMIN_ROLES": "a",
		"MONGO_URI": uri,
	}
	lookup := func(k string) (string, bool) { v, ok := env[k]; return v, ok }
	for range 2 { // idempotent
		var out, errb bytes.Buffer
		if code := app.Main([]string{"migrate"}, lookup, &out, &errb, app.BuildInfo{Version: "t", Commit: "c"}); code != 0 {
			t.Fatalf("migrate exit %d: %s", code, errb.String())
		}
		if !strings.Contains(out.String(), "migration complete") {
			t.Errorf("stdout: %s", out.String())
		}
		if strings.Contains(out.String(), uri) && strings.Contains(uri, "@") {
			t.Errorf("uri leaked")
		}
	}
	st, err := store.Open(context.Background(), uri)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close(context.Background()) }()
	names, _ := st.DB.ListCollectionNames(context.Background(), bson.D{})
	if len(names) != len(store.Collections) {
		t.Errorf("collections after migrate: %v", names)
	}
}
