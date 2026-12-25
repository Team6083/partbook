package auth

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	testAudience = "partbook-api"
	testKid      = "key-1"
)

var (
	keyOnce sync.Once
	keys    []*rsa.PrivateKey
)

func testKey(t testing.TB, i int) *rsa.PrivateKey {
	t.Helper()
	keyOnce.Do(func() {
		for range 3 {
			k, err := rsa.GenerateKey(rand.Reader, 2048)
			if err != nil {
				panic(err)
			}
			keys = append(keys, k)
		}
	})
	return keys[i]
}

func jwkFor(kid, use, alg string, k *rsa.PrivateKey) map[string]string {
	m := map[string]string{
		"kty": "RSA", "kid": kid,
		"n": base64.RawURLEncoding.EncodeToString(k.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(k.E)).Bytes()),
	}
	if use != "" {
		m["use"] = use
	}
	if alg != "" {
		m["alg"] = alg
	}
	return m
}

// fakeIdP serves discovery and JWKS and counts requests.
type fakeIdP struct {
	srv           *httptest.Server
	mu            sync.Mutex
	jwks          []map[string]string
	issuerInDoc   string
	failDiscovery atomic.Bool
	moved         atomic.Bool // the JWKS is at /jwks-moved, /jwks is gone
	misdirect     atomic.Bool // discovery names /jwks-moved in any case
	discoveryHits atomic.Int32
	jwksHits      atomic.Int32
	gate          atomic.Pointer[gate]
}

// gate holds the fake IdP's responses back until release is called.
type gate struct {
	entered chan struct{} // receives one value per held request
	open    chan struct{}
	release func()
}

// hang makes later requests to the IdP block.
func (f *fakeIdP) hang(t *testing.T) *gate {
	t.Helper()
	g := &gate{entered: make(chan struct{}, 100), open: make(chan struct{})}
	g.release = sync.OnceFunc(func() { close(g.open) })
	t.Cleanup(g.release) // runs before the server is closed
	f.gate.Store(g)
	return g
}

func (f *fakeIdP) wait() {
	if g := f.gate.Load(); g != nil {
		g.entered <- struct{}{}
		<-g.open
	}
}

func newFakeIdP(t *testing.T) *fakeIdP {
	t.Helper()
	f := &fakeIdP{jwks: []map[string]string{jwkFor(testKid, "sig", "RS256", testKey(t, 0))}}
	mux := http.NewServeMux()
	mux.HandleFunc("/realms/test/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		f.discoveryHits.Add(1)
		f.wait()
		if f.failDiscovery.Load() {
			http.Error(w, "down", http.StatusInternalServerError)
			return
		}
		issuer := f.issuerInDoc
		if issuer == "" {
			issuer = f.issuer()
		}
		path := "/jwks"
		if f.moved.Load() || f.misdirect.Load() {
			path = "/jwks-moved"
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": issuer, "jwks_uri": f.srv.URL + path})
	})
	jwks := func(moved bool) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			f.jwksHits.Add(1)
			f.wait()
			if f.moved.Load() != moved {
				http.NotFound(w, r)
				return
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": f.jwks})
		}
	}
	mux.HandleFunc("/jwks", jwks(false))
	mux.HandleFunc("/jwks-moved", jwks(true))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeIdP) issuer() string { return f.srv.URL + "/realms/test" }

func (f *fakeIdP) setJWKS(keys ...map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.jwks = keys
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *clock { return &clock{t: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)} }

func newVerifier(f *fakeIdP, c *clock) *Verifier {
	return NewVerifier(VerifierConfig{
		Issuer: f.issuer(), Audience: testAudience, ClockSkew: time.Minute,
		HTTPClient: f.srv.Client(), Now: c.Now,
	})
}

// claimsFor returns a valid access token payload.
func claimsFor(f *fakeIdP, c *clock) jwt.MapClaims {
	now := c.Now()
	return jwt.MapClaims{
		"iss": f.issuer(), "aud": []string{"account", testAudience}, "sub": "user-1",
		"iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix(), "typ": "Bearer",
		"name": "Ada Lovelace", "preferred_username": "ada",
		"realm_access":    map[string]any{"roles": []string{"staff"}},
		"resource_access": map[string]any{testAudience: map[string]any{"roles": []string{"maintainer"}}},
	}
}

func sign(t *testing.T, method jwt.SigningMethod, key any, kid string, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	if kid != "" {
		tok.Header["kid"] = kid
	}
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestVerify(t *testing.T) {
	type tc struct {
		name    string
		mutate  func(c jwt.MapClaims)
		token   func(t *testing.T, base jwt.MapClaims) string // overrides default signing
		wantErr error
		check   func(t *testing.T, p *Principal)
	}
	rs := func(t *testing.T, claims jwt.MapClaims) string {
		return sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claims)
	}
	tests := []tc{
		{name: "good token", check: func(t *testing.T, p *Principal) {
			if p.Sub != "user-1" || p.Name != "Ada Lovelace" || p.Email != "" {
				t.Errorf("principal %+v", p)
			}
			if len(p.Roles.Realm) != 1 || p.Roles.Realm[0] != "staff" || p.Roles.Client[testAudience][0] != "maintainer" {
				t.Errorf("roles %+v", p.Roles)
			}
		}},
		{name: "name falls back to preferred_username", mutate: func(c jwt.MapClaims) { delete(c, "name") },
			check: func(t *testing.T, p *Principal) {
				if p.Name != "ada" {
					t.Errorf("name %q", p.Name)
				}
			}},
		{name: "name falls back to sub", mutate: func(c jwt.MapClaims) { delete(c, "name"); delete(c, "preferred_username") },
			check: func(t *testing.T, p *Principal) {
				if p.Name != "user-1" {
					t.Errorf("name %q", p.Name)
				}
			}},
		{name: "email", mutate: func(c jwt.MapClaims) { c["email"] = "ada@example.com" },
			check: func(t *testing.T, p *Principal) {
				if p.Email != "ada@example.com" {
					t.Errorf("email %q", p.Email)
				}
			}},
		{name: "aud as plain string", mutate: func(c jwt.MapClaims) { c["aud"] = testAudience }},
		{name: "bad signature", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodRS256, testKey(t, 1), testKid, c) // signed by another key, same kid
		}, wantErr: ErrInvalidToken},
		{name: "HS256 with public modulus as secret", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodHS256, testKey(t, 0).N.Bytes(), testKid, c)
		}, wantErr: ErrInvalidToken},
		{name: "alg none", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodNone, jwt.UnsafeAllowNoneSignatureType, testKid, c)
		}, wantErr: ErrInvalidToken},
		{name: "RS384 not allowed", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodRS384, testKey(t, 0), testKid, c)
		}, wantErr: ErrInvalidToken},
		{name: "wrong issuer", mutate: func(c jwt.MapClaims) { c["iss"] = "https://evil.example.com/realms/test" }, wantErr: ErrInvalidToken},
		{name: "missing issuer", mutate: func(c jwt.MapClaims) { delete(c, "iss") }, wantErr: ErrInvalidToken},
		{name: "wrong audience", mutate: func(c jwt.MapClaims) { c["aud"] = []string{"account"} }, wantErr: ErrInvalidToken},
		{name: "missing audience", mutate: func(c jwt.MapClaims) { delete(c, "aud") }, wantErr: ErrInvalidToken},
		{name: "expired beyond skew", mutate: func(c jwt.MapClaims) { c["exp"] = time.Date(2026, 12, 4, 11, 58, 0, 0, time.UTC).Unix() }, wantErr: ErrInvalidToken},
		{name: "expired within skew", mutate: func(c jwt.MapClaims) { c["exp"] = time.Date(2026, 12, 4, 11, 59, 30, 0, time.UTC).Unix() }},
		{name: "missing exp", mutate: func(c jwt.MapClaims) { delete(c, "exp") }, wantErr: ErrInvalidToken},
		{name: "nbf in future beyond skew", mutate: func(c jwt.MapClaims) { c["nbf"] = time.Date(2026, 12, 4, 12, 2, 0, 0, time.UTC).Unix() }, wantErr: ErrInvalidToken},
		{name: "nbf in future within skew", mutate: func(c jwt.MapClaims) { c["nbf"] = time.Date(2026, 12, 4, 12, 0, 30, 0, time.UTC).Unix() }},
		{name: "missing sub", mutate: func(c jwt.MapClaims) { delete(c, "sub") }, wantErr: ErrInvalidToken},
		{name: "empty sub", mutate: func(c jwt.MapClaims) { c["sub"] = "" }, wantErr: ErrInvalidToken},
		{name: "typ ID", mutate: func(c jwt.MapClaims) { c["typ"] = "ID" }, wantErr: ErrInvalidToken},
		{name: "typ Refresh", mutate: func(c jwt.MapClaims) { c["typ"] = "Refresh" }, wantErr: ErrInvalidToken},
		{name: "typ Offline", mutate: func(c jwt.MapClaims) { c["typ"] = "Offline" }, wantErr: ErrInvalidToken},
		{name: "typ missing", mutate: func(c jwt.MapClaims) { delete(c, "typ") }, wantErr: ErrInvalidToken},
		{name: "unknown kid", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodRS256, testKey(t, 0), "nope", c)
		}, wantErr: ErrInvalidToken},
		{name: "no kid", token: func(t *testing.T, c jwt.MapClaims) string {
			return sign(t, jwt.SigningMethodRS256, testKey(t, 0), "", c)
		}, wantErr: ErrInvalidToken},
		{name: "garbage", token: func(t *testing.T, c jwt.MapClaims) string { return "not.a.jwt" }, wantErr: ErrInvalidToken},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := newFakeIdP(t), newClock()
			v := newVerifier(f, c)
			claims := claimsFor(f, c)
			if tt.mutate != nil {
				tt.mutate(claims)
			}
			raw := rs(t, claims)
			if tt.token != nil {
				raw = tt.token(t, claims)
			}
			p, err := v.Verify(context.Background(), raw)
			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Fatalf("err = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tt.check != nil {
				tt.check(t, p)
			}
		})
	}
}

func TestJWKFiltering(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	f.setJWKS(
		jwkFor("sig-kid", "sig", "", testKey(t, 0)),
		jwkFor("nouse-kid", "", "", testKey(t, 1)),
		jwkFor("enc-kid", "enc", "", testKey(t, 2)),
		jwkFor("hs-kid", "sig", "HS256", testKey(t, 2)), // JWK names a disallowed alg
	)
	v := newVerifier(f, c)
	for kid, key := range map[string]int{"sig-kid": 0, "nouse-kid": 1, "enc-kid": 2, "hs-kid": 2} {
		wantOK := kid == "sig-kid" || kid == "nouse-kid"
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodRS256, testKey(t, key), kid, claimsFor(f, c)))
		if (err == nil) != wantOK {
			t.Errorf("kid %s: err=%v wantOK=%v", kid, err, wantOK)
		}
		// Refetch gate must not matter here: all keys were loaded together.
	}
}

func TestUnknownKidRefetchRateLimit(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	ctx := context.Background()

	good := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(ctx, good); err != nil {
		t.Fatal(err)
	}
	if got := f.jwksHits.Load(); got != 1 {
		t.Fatalf("jwks hits after first verify = %d", got)
	}
	// Cached: no refetch.
	if _, err := v.Verify(ctx, good); err != nil || f.jwksHits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, f.jwksHits.Load())
	}

	// The IdP rotates its key; tokens signed with the new key use kid key-2.
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	rotated := sign(t, jwt.SigningMethodRS256, testKey(t, 1), "key-2", claimsFor(f, c))

	// Within one minute of the last fetch: unknown kid must NOT refetch.
	c.Advance(30 * time.Second)
	for range 5 {
		if _, err := v.Verify(ctx, rotated); !errors.Is(err, ErrInvalidToken) {
			t.Fatalf("want ErrInvalidToken, got %v", err)
		}
	}
	if got := f.jwksHits.Load(); got != 1 {
		t.Fatalf("jwks hits within rate-limit window = %d, want 1", got)
	}

	// After the minute, one refetch picks up the new key.
	c.Advance(31 * time.Second)
	if _, err := v.Verify(ctx, rotated); err != nil {
		t.Fatalf("after window: %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits after window = %d, want 2", got)
	}

	// The old key is gone with the refreshed set.
	if _, err := v.Verify(ctx, good); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("old key still accepted: %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2 (rate limited again)", got)
	}
}

func TestJWKSRefreshesWhenStale(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	good := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(context.Background(), good); err != nil {
		t.Fatal(err)
	}
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(2 * time.Hour)
	// Fresh claims for the new clock time; the retired key must stop working.
	stale := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(context.Background(), stale); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("retired key accepted after max age: %v", err)
	}
}

func TestDiscoveryFailureIsLazyAndRetried(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	f.failDiscovery.Store(true)
	v := newVerifier(f, c) // must not touch the network
	if f.discoveryHits.Load() != 0 {
		t.Fatal("constructor performed network I/O")
	}
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream, got %v", err)
	}
	// Backoff: an immediate retry does not hit the IdP again.
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream, got %v", err)
	}
	if got := f.discoveryHits.Load(); got != 1 {
		t.Fatalf("discovery hits = %d, want 1", got)
	}
	// IdP recovers; after the backoff the verifier recovers by itself.
	f.failDiscovery.Store(false)
	c.Advance(10 * time.Second)
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestDiscoveryIssuerMismatch(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	f.issuerInDoc = "https://other.example.com/realms/test"
	v := newVerifier(f, c)
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream, got %v", err)
	}
}

func TestJWKSFailureBeforeFirstLoadIsUpstream(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jwks" {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": f.issuer(), "jwks_uri": f.srv.URL + "/jwks"})
	})
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(context.Background(), tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream (not 401), got %v", err)
	}
}

// logBuf is a goroutine-safe buffer for capturing slog JSON output.
type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

// records returns the captured log records as decoded JSON objects.
func (l *logBuf) records(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.b.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func (l *logBuf) has(t *testing.T, level, msg string) bool {
	for _, r := range l.records(t) {
		if r["level"] == level && r["msg"] == msg {
			return true
		}
	}
	return false
}

func newLoggedVerifier(f *fakeIdP, c *clock) (*Verifier, *logBuf) {
	lb := &logBuf{}
	v := NewVerifier(VerifierConfig{
		Issuer: f.issuer(), Audience: testAudience, ClockSkew: time.Minute,
		HTTPClient: f.srv.Client(), Now: c.Now,
		Logger: slog.New(slog.NewJSONHandler(lb, nil)),
	})
	return v, lb
}

// breakJWKS makes the /jwks endpoint answer 500 while discovery keeps working.
func breakJWKS(f *fakeIdP) {
	f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/jwks" {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": f.issuer(), "jwks_uri": f.srv.URL + "/jwks"})
	})
}

func TestJWKSRefreshFailureKeepsOldCache(t *testing.T) {
	for _, tc := range []struct {
		name    string
		advance time.Duration
		kid     string // kid of the probing token's refetch trigger
	}{
		{"stale cache", 2 * time.Hour, testKid},
		{"unknown kid after min refetch", 2 * MinJWKSRefetch, "other"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, c := newFakeIdP(t), newClock()
			v, lb := newLoggedVerifier(f, c)
			ctx := context.Background()
			if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))); err != nil {
				t.Fatal(err)
			}
			breakJWKS(f)
			c.Advance(tc.advance)
			if tc.kid != testKid { // unknown kid forces the refetch attempt
				if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 1), tc.kid, claimsFor(f, c))); !errors.Is(err, ErrInvalidToken) {
					t.Fatalf("unknown kid: want ErrInvalidToken, got %v", err)
				}
			}
			// The cached key still verifies; a stale cache triggers the failing refetch here.
			if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))); err != nil {
				t.Fatalf("cached key rejected after refresh failure: %v", err)
			}
			waitFetch(t, v)
			if !lb.has(t, "WARN", "jwks refresh failed") {
				t.Fatalf("no WARN \"jwks refresh failed\" record: %v", lb.records(t))
			}
		})
	}
}

func unusableKeys(t *testing.T) []map[string]string {
	ec := map[string]string{"kty": "EC", "kid": "ec-kid", "use": "sig", "crv": "P-256", "x": "AAAA", "y": "AAAA"}
	return []map[string]string{
		jwkFor("enc-kid", "enc", "", testKey(t, 1)),
		jwkFor("rs512-kid", "sig", "RS512", testKey(t, 1)),
		ec,
	}
}

func TestJWKSWithNoUsableKeysIsUpstream(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	f.setJWKS(unusableKeys(t)...)
	v, lb := newLoggedVerifier(f, c)
	ctx := context.Background()
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream, got %v", err)
	}
	var rec map[string]any
	for _, r := range lb.records(t) {
		if r["level"] == "ERROR" && r["msg"] == "jwks has no usable signing keys" {
			rec = r
		}
	}
	if rec == nil {
		t.Fatalf("no ERROR record: %v", lb.records(t))
	}
	if rec["keys_received"] != float64(3) || rec["keys_ignored"] != float64(3) || rec["jwks_uri"] != f.srv.URL+"/jwks" {
		t.Errorf("unexpected log attributes: %v", rec)
	}

	// Backoff applies while nothing is loaded: no hammering.
	if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrUpstream, got %v", err)
	}
	if got := f.jwksHits.Load(); got != 1 {
		t.Fatalf("jwks hits = %d, want 1 within backoff", got)
	}

	// The IdP is fixed; the verifier recovers after the backoff.
	f.setJWKS(jwkFor(testKid, "sig", "RS256", testKey(t, 0)))
	c.Advance(retryBackoff + time.Second)
	if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestJWKSNoUsableKeysIs503AtMiddleware(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	f.setJWKS(unusableKeys(t)...)
	v, _ := newLoggedVerifier(f, c)
	h := New(v, RoleConfig{}).Authenticate(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Authorization", "Bearer "+sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c)))
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "upstream_unavailable") {
		t.Fatalf("got %d %s", rr.Code, rr.Body.String())
	}
}

func TestUnknownKidWithUsableKeysIsInvalidToken(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v, lb := newLoggedVerifier(f, c)
	ctx := context.Background()
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 1), "other-kid", claimsFor(f, c))
	if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrUpstream) {
		t.Fatalf("want ErrInvalidToken, got %v", err)
	}
	c.Advance(2 * MinJWKSRefetch) // allow the refetch; the kid is still missing
	if _, err := v.Verify(ctx, tok); !errors.Is(err, ErrInvalidToken) || errors.Is(err, ErrUpstream) {
		t.Fatalf("after refetch: want ErrInvalidToken, got %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
	if lb.has(t, "ERROR", "jwks has no usable signing keys") {
		t.Fatal("unexpected no-usable-keys error for a JWKS with usable keys")
	}
}

func TestOldCacheSurvivesJWKSWithNoUsableKeys(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v, lb := newLoggedVerifier(f, c)
	ctx := context.Background()
	if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))); err != nil {
		t.Fatal(err)
	}
	f.setJWKS(unusableKeys(t)...)
	c.Advance(2 * time.Hour) // stale: forces a refetch that yields nothing usable
	if _, err := v.Verify(ctx, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))); err != nil {
		t.Fatalf("old key rejected: %v", err)
	}
	waitFetch(t, v)
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
	if !lb.has(t, "ERROR", "jwks has no usable signing keys") {
		t.Fatalf("no ERROR record: %v", lb.records(t))
	}
}

// patience bounds waits for things that must happen without the IdP answering.
// It is shorter than fetchTimeout, so that a request stuck behind a fetch fails.
const patience = 2 * time.Second

func await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(patience):
		t.Fatalf("timed out waiting for %s", what)
		panic("unreachable")
	}
}

// waitFetch waits for the running background fetch, if there is one.
func waitFetch(t *testing.T, v *Verifier) {
	t.Helper()
	v.mu.Lock()
	done := v.inflight
	v.mu.Unlock()
	if done != nil {
		await(t, done, "background fetch")
	}
}

func verifyAsync(ctx context.Context, v *Verifier, token string) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := v.Verify(ctx, token)
		ch <- err
	}()
	return ch
}

// wantGivenUp checks the error of a request whose context ended while waiting.
func wantGivenUp(t *testing.T, err error) {
	t.Helper()
	if !errors.Is(err, ErrUpstream) || !errors.Is(err, context.Canceled) || errors.Is(err, ErrInvalidToken) {
		t.Errorf("cancelled caller: err = %v, want ErrUpstream and context.Canceled", err)
	}
}

// loadedVerifier returns a verifier that has cached the first key.
func loadedVerifier(t *testing.T) (*fakeIdP, *clock, *Verifier) {
	t.Helper()
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	return f, c, v
}

func TestCancelledCallerAfterRotation(t *testing.T) {
	f, c, v := loadedVerifier(t)
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(MinJWKSRefetch + time.Second)
	rotated := sign(t, jwt.SigningMethodRS256, testKey(t, 1), "key-2", claimsFor(f, c))

	g := f.hang(t)
	ctx, cancel := context.WithCancel(context.Background())
	first := verifyAsync(ctx, v, rotated)
	await(t, g.entered, "jwks request")
	cancel()
	wantGivenUp(t, await(t, first, "cancelled caller"))
	g.release()

	// Same minute: the fetch the first caller started must still take effect.
	if err := await(t, verifyAsync(context.Background(), v, rotated), "second caller"); err != nil {
		t.Fatalf("valid token after a cancelled caller: %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
}

func TestCancelledCallerAtColdStart(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	g := f.hang(t)
	ctx, cancel := context.WithCancel(context.Background())
	first := verifyAsync(ctx, v, tok)
	await(t, g.entered, "discovery request")
	cancel()
	wantGivenUp(t, await(t, first, "cancelled caller"))
	g.release()

	if err := await(t, verifyAsync(context.Background(), v, tok), "second caller"); err != nil {
		t.Fatalf("valid token after a cancelled caller: %v", err)
	}
	if d, j := f.discoveryHits.Load(), f.jwksHits.Load(); d != 1 || j != 1 {
		t.Fatalf("hits: discovery %d, jwks %d, want 1 and 1", d, j)
	}
}

func TestCachedKeyServedWhileIdPHangs(t *testing.T) {
	f, c, v := loadedVerifier(t)
	c.Advance(MinJWKSRefetch + time.Second)
	good := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	g := f.hang(t)
	unknown := verifyAsync(context.Background(), v,
		sign(t, jwt.SigningMethodRS256, testKey(t, 1), "nope", claimsFor(f, c)))
	await(t, g.entered, "jwks request")

	if err := await(t, verifyAsync(context.Background(), v, good), "cached key"); err != nil {
		t.Fatal(err)
	}
	g.release()
	if err := await(t, unknown, "unknown kid"); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("unknown kid: %v", err)
	}
}

func TestStaleCacheServedWhileRefreshing(t *testing.T) {
	f, c, v := loadedVerifier(t)
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(jwksMaxAge)
	old := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	g := f.hang(t)
	for range 3 {
		if err := await(t, verifyAsync(context.Background(), v, old), "stale key"); err != nil {
			t.Fatal(err)
		}
	}
	await(t, g.entered, "background refresh")
	g.release()
	waitFetch(t, v)

	if _, err := v.Verify(context.Background(), old); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("retired key after refresh: %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
}

func TestConcurrentUnknownKidsShareOneFetch(t *testing.T) {
	f, c, v := loadedVerifier(t)
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(MinJWKSRefetch + time.Second)
	rotated := sign(t, jwt.SigningMethodRS256, testKey(t, 1), "key-2", claimsFor(f, c))
	unknown := sign(t, jwt.SigningMethodRS256, testKey(t, 1), "nope", claimsFor(f, c))

	g := f.hang(t)
	var good, bad []<-chan error
	for range 20 {
		good = append(good, verifyAsync(context.Background(), v, rotated))
		bad = append(bad, verifyAsync(context.Background(), v, unknown))
	}
	await(t, g.entered, "jwks request")
	g.release()
	for i := range good {
		if err := await(t, good[i], "rotated key"); err != nil {
			t.Errorf("rotated key: %v", err)
		}
		if err := await(t, bad[i], "unknown kid"); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("unknown kid: %v", err)
		}
	}
	// Still rate limited afterwards.
	if _, err := v.Verify(context.Background(), unknown); !errors.Is(err, ErrInvalidToken) {
		t.Errorf("unknown kid: %v", err)
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
}

func TestWaiterStopsWhenItsContextEnds(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

	g := f.hang(t)
	patient := verifyAsync(context.Background(), v, tok)
	await(t, g.entered, "discovery request")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wantGivenUp(t, await(t, verifyAsync(ctx, v, tok), "cancelled waiter"))
	g.release()
	if err := await(t, patient, "patient waiter"); err != nil {
		t.Fatal(err)
	}
}

// panicOnce panics on the first request for a path ending in suffix.
type panicOnce struct {
	next   http.RoundTripper
	suffix string
	done   atomic.Bool
}

func (p *panicOnce) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, p.suffix) && p.done.CompareAndSwap(false, true) {
		panic("boom")
	}
	return p.next.RoundTrip(r)
}

func TestPanicInFetchIsAFailure(t *testing.T) {
	for _, suffix := range []string{"/openid-configuration", "/jwks"} {
		t.Run(suffix, func(t *testing.T) {
			f, c := newFakeIdP(t), newClock()
			v, lb := newLoggedVerifier(f, c)
			v.cfg.HTTPClient = &http.Client{Transport: &panicOnce{next: f.srv.Client().Transport, suffix: suffix}}
			tok := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))

			if err := await(t, verifyAsync(context.Background(), v, tok), "panicking fetch"); !errors.Is(err, ErrUpstream) {
				t.Fatalf("want ErrUpstream, got %v", err)
			}
			if !lb.has(t, "ERROR", "identity provider fetch panicked") {
				t.Errorf("no panic record: %v", lb.records(t))
			}
			c.Advance(retryBackoff)
			if err := await(t, verifyAsync(context.Background(), v, tok), "retry"); err != nil {
				t.Fatalf("after the panic: %v", err)
			}
		})
	}
}

// Without traffic nothing has noticed that a key was withdrawn, so no caller
// is answered from the cache before a refresh was tried, whoever started it.
func TestWithdrawnKeyRefusedAfterIdle(t *testing.T) {
	f, c, v := loadedVerifier(t)
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(72 * time.Hour)
	g := f.hang(t)
	unknown := verifyAsync(context.Background(), v, sign(t, jwt.SigningMethodRS256, testKey(t, 1), "other", claimsFor(f, c)))
	await(t, g.entered, "refresh")
	old := verifyAsync(context.Background(), v, sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c)))
	select {
	case err := <-old:
		t.Fatalf("answered before the refresh ended: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	g.release()
	for _, ch := range []<-chan error{unknown, old} {
		if err := await(t, ch, "caller"); !errors.Is(err, ErrInvalidToken) {
			t.Errorf("err = %v", err)
		}
	}
}

// One failed refresh must not count as a fresh cache.
func TestFailedRefreshIsRetried(t *testing.T) {
	f, c, v := loadedVerifier(t)
	verify := func() error {
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c)))
		waitFetch(t, v)
		return err
	}
	f.setJWKS(unusableKeys(t)...) // a failed fetch
	c.Advance(72 * time.Hour)     // idle, and then the provider is down: keep serving
	for range 2 {
		if err := verify(); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.jwksHits.Load(); got != 2 {
		t.Fatalf("jwks hits = %d, want 2", got)
	}
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	c.Advance(MinJWKSRefetch)
	if err := verify(); err != nil { // served while refreshing
		t.Fatal(err)
	}
	if err := verify(); !errors.Is(err, ErrInvalidToken) {
		t.Fatalf("withdrawn key a minute after a failed refresh: %v", err)
	}
}

// A timeout takes as long as the backoff, which therefore counts from its end.
func TestBackoffCountsFromTheEnd(t *testing.T) {
	for _, held := range []string{"discovery", "jwks"} {
		t.Run(held, func(t *testing.T) {
			f, c := newFakeIdP(t), newClock()
			f.failDiscovery.Store(held == "discovery")
			f.setJWKS(unusableKeys(t)...) // a failed fetch
			v := newVerifier(f, c)
			token := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
			g := f.hang(t)
			ch := verifyAsync(context.Background(), v, token)
			await(t, g.entered, "discovery")
			if held == "jwks" { // let discovery through and hold the next request
				first := g
				g = f.hang(t)
				first.release()
				await(t, g.entered, "jwks fetch")
			}
			c.Advance(retryBackoff)
			g.release()
			if err := await(t, ch, "caller"); !errors.Is(err, ErrUpstream) {
				t.Fatal(err)
			}
			hits := f.discoveryHits.Load() + f.jwksHits.Load()
			if _, err := v.Verify(context.Background(), token); !errors.Is(err, ErrUpstream) {
				t.Fatal(err)
			}
			if got := f.discoveryHits.Load() + f.jwksHits.Load(); got != hits {
				t.Fatalf("%d requests, want %d", got, hits)
			}
		})
	}
}

// A provider that moves its jwks_uri is followed without a restart: the refresh
// after a failed one runs discovery again, within the usual rate limit.
func TestMovedJWKSURIIsRediscovered(t *testing.T) {
	f, c, v := loadedVerifier(t)
	f.moved.Store(true)
	f.setJWKS(jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
	verify := func(key int, kid string) error {
		_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodRS256, testKey(t, key), kid, claimsFor(f, c)))
		return err
	}
	hits := func(discovery, jwks int32) {
		t.Helper()
		if d, j := f.discoveryHits.Load(), f.jwksHits.Load(); d != discovery || j != jwks {
			t.Fatalf("hits: discovery %d, jwks %d, want %d and %d", d, j, discovery, jwks)
		}
	}

	// The old URI fails, so the same refresh finds the new one.
	c.Advance(MinJWKSRefetch)
	if err := verify(1, "key-2"); err != nil {
		t.Fatalf("new key after the move: %v", err)
	}
	hits(2, 3)

	// Later refreshes use it, without discovery.
	c.Advance(MinJWKSRefetch)
	if err := verify(1, "other"); !errors.Is(err, ErrInvalidToken) {
		t.Fatal(err)
	}
	hits(2, 4)
}

// The same before any keys were loaded: the first discovery may already have
// named a URI that is gone.
func TestMovedJWKSURIIsRediscoveredBeforeFirstLoad(t *testing.T) {
	f, c := newFakeIdP(t), newClock()
	v := newVerifier(f, c)
	token := sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c))
	step := func(wantOK bool, discovery, jwks int32) {
		t.Helper()
		_, err := v.Verify(context.Background(), token)
		if wantOK && err != nil || !wantOK && !errors.Is(err, ErrUpstream) {
			t.Fatalf("err %v, want ok %v", err, wantOK)
		}
		if d, j := f.discoveryHits.Load(), f.jwksHits.Load(); d != discovery || j != jwks {
			t.Fatalf("hits: discovery %d, jwks %d, want %d and %d", d, j, discovery, jwks)
		}
	}

	f.misdirect.Store(true) // discovery names a URI that gives no keys
	step(false, 1, 1)
	f.misdirect.Store(false)
	step(false, 1, 1) // within the backoff
	c.Advance(retryBackoff)
	step(true, 2, 3)
}

// When discovery fails or names a URI without keys, the old keys and the old
// URI stay in use.
func TestFailedRediscoveryKeepsOldURI(t *testing.T) {
	for name, breakDiscovery := range map[string]func(*fakeIdP){
		"discovery fails":   func(f *fakeIdP) { f.failDiscovery.Store(true) },
		"new URI not found": func(f *fakeIdP) { f.misdirect.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			f, c, v := loadedVerifier(t)
			verify := func(key int, kid string) error {
				_, err := v.Verify(context.Background(), sign(t, jwt.SigningMethodRS256, testKey(t, key), kid, claimsFor(f, c)))
				return err
			}
			breakDiscovery(f)
			f.setJWKS(unusableKeys(t)...) // a failed refresh
			c.Advance(MinJWKSRefetch)
			if err := verify(1, "key-2"); !errors.Is(err, ErrInvalidToken) {
				t.Fatal(err)
			}
			if d := f.discoveryHits.Load(); d != 2 {
				t.Fatalf("%d discoveries, want 2", d)
			}
			if err := verify(0, testKid); err != nil {
				t.Fatalf("cached key: %v", err)
			}

			f.setJWKS(jwkFor(testKid, "sig", "RS256", testKey(t, 0)), jwkFor("key-2", "sig", "RS256", testKey(t, 1)))
			c.Advance(MinJWKSRefetch)
			if err := verify(1, "key-2"); err != nil {
				t.Fatalf("new key from the old URI: %v", err)
			}
		})
	}
}

// A request that gives up waiting for signing keys because its client left is
// not a server error; a provider that is down is.
func TestCancelledWaiterIsNotAnError(t *testing.T) {
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(slog.New(slog.DiscardHandler)) })

	f, c := newFakeIdP(t), newClock()
	v, _ := newLoggedVerifier(f, c)
	h := New(v, RoleConfig{}).Authenticate(http.NotFoundHandler())
	request := func(ctx context.Context) {
		req := httptest.NewRequest(http.MethodGet, "/x", nil).WithContext(ctx)
		req.Header.Set("Authorization", "Bearer "+sign(t, jwt.SigningMethodRS256, testKey(t, 0), testKid, claimsFor(f, c)))
		h.ServeHTTP(httptest.NewRecorder(), req)
	}

	g := f.hang(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request(ctx)
	if got := logs.String(); !strings.Contains(got, `"level":"WARN","msg":"request cancelled before it was answered"`) ||
		strings.Contains(got, `"level":"ERROR"`) {
		t.Errorf("cancelled request: %s", got)
	}

	logs.Reset()
	f.failDiscovery.Store(true)
	g.release()
	request(context.Background())
	if got := logs.String(); !strings.Contains(got, `"level":"ERROR","msg":"request failed"`) {
		t.Errorf("provider down: %s", got)
	}
}
